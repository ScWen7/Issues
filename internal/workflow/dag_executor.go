package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

// SignalPlanNodeInput delivers a human approval/rejection signal to a waiting checkpoint PlanNode.
type SignalPlanNodeInput struct {
	RunID           string               `json:"runId"`
	NodeKey         string               `json:"nodeKey"`
	Decision        string               `json:"decision"` // approve | reject
	Comment         string               `json:"comment,omitempty"`
	SelectedOption  string               `json:"selectedOption,omitempty"`
	AutoAdvance     *bool                `json:"autoAdvance,omitempty"`
	Async           bool                 `json:"async,omitempty"`
	WorkspaceMode   domain.WorkspaceMode `json:"workspaceMode,omitempty"`
	DisableWorktree bool                 `json:"disableWorktree,omitempty"`
}

// RetryPlanNodeInput retries one StagePlanNode and cascades reset/stale marking to downstream dependents.
type RetryPlanNodeInput struct {
	RunID           string               `json:"runId"`
	StageKey        domain.StageKey      `json:"stageKey"`
	NodeKey         string               `json:"nodeKey"`
	PromptOverride  string               `json:"promptOverride,omitempty"`
	ModelAlias      string               `json:"modelAlias,omitempty"`
	ModelOverride   *domain.ModelSpec    `json:"modelOverride,omitempty"`
	Cascade         bool                 `json:"cascade,omitempty"`
	Async           bool                 `json:"async,omitempty"`
	WorkspaceMode   domain.WorkspaceMode `json:"workspaceMode,omitempty"`
	DisableWorktree bool                 `json:"disableWorktree,omitempty"`
}

// SignalPlanNode records human confirmation/rejection for an implement DAG checkpoint node
// and optionally resumes downstream work packages.
func (e *Engine) SignalPlanNode(ctx context.Context, in SignalPlanNodeInput) (domain.StagePlanNode, error) {
	decision := strings.TrimSpace(strings.ToLower(in.Decision))
	if decision != "approve" && decision != "reject" {
		return domain.StagePlanNode{}, fmt.Errorf("%w: decision 必须为 approve 或 reject", ErrInvalidAdvance)
	}
	if strings.TrimSpace(in.NodeKey) == "" {
		return domain.StagePlanNode{}, fmt.Errorf("%w: nodeKey 不能为空", ErrInvalidAdvance)
	}

	if err := e.acquireRunLock(in.RunID, &ctx); err != nil {
		return domain.StagePlanNode{}, err
	}
	releaseLockOnReturn := true
	defer func() {
		if releaseLockOnReturn {
			e.releaseRunLock(in.RunID)
		}
	}()

	run, err := e.store.GetRun(ctx, in.RunID)
	if err != nil {
		return domain.StagePlanNode{}, err
	}
	if run.IsHumanTakeoverActive() {
		return domain.StagePlanNode{}, ErrHumanTakeoverActive
	}
	implAct, ok := e.latestStageActivation(ctx, run.ID, domain.StageImplement)
	if !ok {
		return domain.StagePlanNode{}, fmt.Errorf("%w: 当前尚未激活开发实现阶段", ErrInvalidAdvance)
	}
	pn, err := e.store.GetStagePlanNodeByKey(ctx, implAct.ID, strings.TrimSpace(in.NodeKey))
	if err != nil {
		return domain.StagePlanNode{}, err
	}
	if pn.Spec.EffectiveKind() != domain.PlanNodeKindCheckpoint {
		return domain.StagePlanNode{}, fmt.Errorf("%w: 节点 %s 不是阶段卡点（checkpoint）", ErrInvalidAdvance, pn.NodeKey)
	}
	if pn.Status != domain.PlanNodeStatusWaitingHuman {
		return domain.StagePlanNode{}, fmt.Errorf("%w: 节点 %s 当前状态为 %s，未处于等待人工确认状态", ErrInvalidAdvance, pn.NodeKey, pn.Status)
	}

	now := time.Now().UTC()
	sigObj := map[string]any{
		"decision":       decision,
		"comment":        strings.TrimSpace(in.Comment),
		"selectedOption": strings.TrimSpace(in.SelectedOption),
		"decidedAt":      now.Format(time.RFC3339),
	}
	sigBytes, _ := json.Marshal(sigObj)
	pn.HumanSignalJSON = string(sigBytes)
	pn.OutputJSON = string(sigBytes)
	pn.PassCount++
	pn.FinishedAt = &now
	pn.UpdatedAt = now
	if decision == "approve" {
		pn.Status = domain.PlanNodeStatusSucceeded
		pn.ErrorMessage = ""
	} else {
		pn.Status = domain.PlanNodeStatusFailed
		pn.ErrorMessage = strings.TrimSpace(in.Comment)
		if pn.ErrorMessage == "" {
			pn.ErrorMessage = "阶段卡点人工选择退回/中止"
		}
	}
	if err := e.store.UpdateStagePlanNode(ctx, pn); err != nil {
		return domain.StagePlanNode{}, err
	}
	e.resolvePendingGatesForNode(ctx, run.ID, string(domain.StageImplement), now)

	e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
		"event":    "plan_checkpoint_signaled",
		"stageKey": domain.StageImplement,
		"nodeKey":  pn.NodeKey,
		"decision": decision,
		"comment":  in.Comment,
		"message":  fmt.Sprintf("阶段卡点「%s」收到人工信号：%s", pn.Spec.Title, decision),
	})

	if decision == "reject" {
		implAct.Status = domain.NodeStatusBlocked
		implAct.UpdatedAt = now
		_ = e.store.UpdateNodeActivation(ctx, implAct)
		run.Status = domain.RunStatusFailed
		run.UpdatedAt = now
		_ = e.store.UpdateRun(ctx, run)
		return pn, nil
	}

	autoAdvance := true
	if in.AutoAdvance != nil {
		autoAdvance = *in.AutoAdvance
	}
	if !autoAdvance {
		implAct.Status = domain.NodeStatusPending
		implAct.UpdatedAt = now
		_ = e.store.UpdateNodeActivation(ctx, implAct)
		run.Status = domain.RunStatusPending
		run.UpdatedAt = now
		_ = e.store.UpdateRun(ctx, run)
		return pn, nil
	}

	resumeIn := RunStageInput{
		RunID:           run.ID,
		StageKey:        domain.StageImplement,
		ActivationID:    implAct.ID,
		TriggeredBy:     "checkpoint_signal",
		DisableWorktree: resolveDisableWorktree(run, in.WorkspaceMode, in.DisableWorktree, false),
		Action:          StageActionStart,
		PromptOverride:  strings.TrimSpace(in.Comment),
	}
	if in.Async {
		releaseLockOnReturn = false
		bgCtx, cancel := newRunContext(ctx, defaultRunSafetyTimeout)
		e.registerRunCancel(run.ID, cancel)
		go func() {
			defer e.releaseRunLock(run.ID)
			defer func() {
				if r := recover(); r != nil {
					slog.Error("panic in SignalPlanNode resume", "runId", run.ID, "panic", r)
				}
			}()
			defer cancel(nil)
			_, _ = e.runStageLocked(bgCtx, resumeIn)
		}()
		return pn, nil
	}

	if _, runErr := e.runStageLocked(ctx, resumeIn); runErr != nil {
		return pn, runErr
	}
	updatedPN, getErr := e.store.GetStagePlanNodeByKey(ctx, implAct.ID, pn.NodeKey)
	if getErr == nil {
		return updatedPN, nil
	}
	return pn, nil
}

// RetryPlanNode resets a single StagePlanNode (plus its transitive downstream dependents in the DAG
// and _final_gate), marks ONLY affected step attempts stale (leaving unrelated sibling work packages
// succeeded), and re-executes the implement DAG.
func (e *Engine) RetryPlanNode(ctx context.Context, in RetryPlanNodeInput) (domain.NodeAttempt, error) {
	if strings.TrimSpace(in.NodeKey) == "" {
		return domain.NodeAttempt{}, fmt.Errorf("%w: nodeKey 不能为空", ErrInvalidAdvance)
	}
	if in.StageKey == "" {
		in.StageKey = domain.StageImplement
	}
	if in.StageKey != domain.StageImplement {
		return domain.NodeAttempt{}, fmt.Errorf("%w: 仅开发实现阶段支持按工作包局部重试", ErrInvalidAdvance)
	}

	if err := e.acquireRunLock(in.RunID, &ctx); err != nil {
		return domain.NodeAttempt{}, err
	}
	releaseLockOnReturn := true
	defer func() {
		if releaseLockOnReturn {
			e.releaseRunLock(in.RunID)
		}
	}()

	run, err := e.store.GetRun(ctx, in.RunID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	if run.IsHumanTakeoverActive() {
		return domain.NodeAttempt{}, ErrHumanTakeoverActive
	}
	task, err := e.store.GetTask(ctx, run.TaskID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	if err := e.enforceStagePreconditionsLocked(ctx, run, task, domain.StageImplement); err != nil {
		return domain.NodeAttempt{}, err
	}

	implAct, ok := e.latestStageActivation(ctx, run.ID, domain.StageImplement)
	if !ok {
		return domain.NodeAttempt{}, fmt.Errorf("%w: 当前尚未进入开发实现阶段", ErrInvalidAdvance)
	}
	allPNs, err := e.store.ListStagePlanNodes(ctx, implAct.ID)
	if err != nil || len(allPNs) == 0 {
		return domain.NodeAttempt{}, fmt.Errorf("%w: 当前轮次没有可局部重试的工作包", ErrInvalidAdvance)
	}

	targetKey := strings.TrimSpace(in.NodeKey)
	pnByKey := make(map[string]domain.StagePlanNode, len(allPNs))
	for _, n := range allPNs {
		pnByKey[n.NodeKey] = n
	}
	if _, exists := pnByKey[targetKey]; !exists {
		return domain.NodeAttempt{}, fmt.Errorf("%w: 工作包 %q 不存在", ErrInvalidAdvance, targetKey)
	}

	resetKeys := computeAffectedPlanNodeKeys(allPNs, []string{targetKey}, true)
	now := time.Now().UTC()
	staleReason := fmt.Sprintf("局部重试工作包 %s，重置其及下游证据", targetKey)
	if err := e.store.WithTransaction(ctx, func(tx repo.Store) error {
		for i := range allPNs {
			n := &allPNs[i]
			if !resetKeys[n.NodeKey] {
				continue
			}
			if err := tx.MarkAttemptsStaleByPlanNode(ctx, implAct.ID, n.ID, staleReason); err != nil {
				return err
			}
			if n.ParentNodeKey != "" && resetKeys[n.ParentNodeKey] {
				if err := tx.DeleteStagePlanNode(ctx, n.ID); err != nil {
					return err
				}
				continue
			}
			n.SourcePlanNodeID = ""
			n.Status = domain.PlanNodeStatusPending
			n.ErrorMessage = ""
			n.OutputJSON = ""
			n.HumanSignalJSON = ""
			n.StartedAt = nil
			n.FinishedAt = nil
			n.UpdatedAt = now
			if err := tx.UpdateStagePlanNode(ctx, *n); err != nil {
				return err
			}
		}

		// Mark existing delivery receipts stale before re-producing.
		return invalidateDownstreamLocked(ctx, tx, run, domain.StageImplement, staleReason, false)
	}); err != nil {
		return domain.NodeAttempt{}, err
	}
	e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
		"event":    "plan_node_retried",
		"stageKey": domain.StageImplement,
		"nodeKey":  targetKey,
		"message":  fmt.Sprintf("已保留无关已通过工作包，仅局部重跑「%s」及其下游…", targetKey),
	})

	runIn := RunStageInput{
		RunID:           run.ID,
		StageKey:        domain.StageImplement,
		ActivationID:    implAct.ID,
		TriggeredBy:     "plan_node_retry",
		DisableWorktree: resolveDisableWorktree(run, in.WorkspaceMode, in.DisableWorktree, false),
		Action:          StageActionStart,
		PlanNodeKey:     targetKey,
		PromptOverride:  in.PromptOverride,
		ModelAlias:      in.ModelAlias,
		ModelOverride:   in.ModelOverride,
	}
	if in.Async {
		releaseLockOnReturn = false
		bgCtx, cancel := newRunContext(ctx, defaultRunSafetyTimeout)
		e.registerRunCancel(run.ID, cancel)
		go func() {
			defer e.releaseRunLock(run.ID)
			defer func() {
				if r := recover(); r != nil {
					slog.Error("panic in RetryPlanNode", "runId", run.ID, "nodeKey", targetKey, "panic", r)
				}
			}()
			defer cancel(nil)
			_, _ = e.runStageLocked(bgCtx, runIn)
		}()
		return domain.NodeAttempt{
			RunID:     run.ID,
			TaskID:    run.TaskID,
			NodeKey:   targetKey,
			StageKey:  domain.StageImplement,
			Status:    domain.NodeStatusRunning,
			StartedAt: now,
		}, nil
	}

	return e.runStageLocked(ctx, runIn)
}

func computeAffectedPlanNodeKeys(all []domain.StagePlanNode, seeds []string, includeFinalGate bool) map[string]bool {
	affected := make(map[string]bool, len(all))
	for _, s := range seeds {
		s = strings.TrimSpace(s)
		if s != "" {
			affected[s] = true
		}
	}
	changed := true
	for changed {
		changed = false
		for _, n := range all {
			if affected[n.NodeKey] {
				continue
			}
			// If parent forEach is affected, all its children are affected; if a child is affected, parent & downstream wait.
			if n.ParentNodeKey != "" && affected[n.ParentNodeKey] {
				affected[n.NodeKey] = true
				changed = true
				continue
			}
			for _, dep := range n.Spec.Needs {
				if affected[dep] {
					affected[n.NodeKey] = true
					changed = true
					break
				}
			}
			if !affected[n.NodeKey] && n.Spec.Loop != nil && affected[n.Spec.Loop.BackTo] {
				affected[n.NodeKey] = true
				changed = true
			}
		}
	}
	if includeFinalGate {
		for _, n := range all {
			if n.NodeKey == domain.SOPKeyFinalGate {
				affected[n.NodeKey] = true
			}
		}
	}
	return affected
}

type dagWorkerOutcome struct {
	releaseWorkspace func()
	node             domain.StagePlanNode
	repoLock         string
	baseCommit       string
	branch           string
	queueCancelled   bool
	isForEach        bool
	stageRes         StageResult
	attempt          domain.NodeAttempt
	err              error
}

func effectivePlanNodeRepoKey(proj domain.Project, act domain.NodeActivation, spec domain.PlanNodeSpec) string {
	if r := strings.TrimSpace(spec.RepoKey); r != "" {
		return r
	}
	if act.SubSOPSnapshots != nil {
		if sub, ok := act.SubSOPSnapshots[spec.EffectiveSOPKey()]; ok {
			if r := strings.TrimSpace(sub.TargetRepo); r != "" {
				return r
			}
		}
	}
	return strings.TrimSpace(proj.PrimaryRepoName())
}

func repoLockKey(repoKey string) string {
	if r := strings.TrimSpace(repoKey); r != "" {
		return r
	}
	return "__primary__"
}

func cloneRunForWorker(r domain.Run) domain.Run {
	if len(r.ModelOverrides) > 0 {
		mo := make(map[string]domain.ModelSpec, len(r.ModelOverrides))
		for k, v := range r.ModelOverrides {
			mo[k] = v
		}
		r.ModelOverrides = mo
	}
	if len(r.RepoWorkspaces) > 0 {
		rw := make(map[string]domain.RepoWorkspace, len(r.RepoWorkspaces))
		for k, v := range r.RepoWorkspaces {
			rw[k] = v
		}
		r.RepoWorkspaces = rw
	}
	return r
}

// executeImplementDAGLocked executes the frozen ExecutionPlan inside an implement StageActivation,
// handling needs, when, continueOnFailure, checkpoint pauses, forEach groups, bounded loops,
// optional project _final_gate, and single unified DeliveryReceipt publication.
func (e *Engine) executeImplementDAGLocked(
	ctx context.Context,
	proj domain.Project,
	task domain.Task,
	run domain.Run,
	act domain.NodeActivation,
	in RunStageInput,
	attempts []domain.NodeAttempt,
) (domain.NodeAttempt, error) {
	if act.ExecutionPlan == nil || len(act.ExecutionPlan.Nodes) == 0 {
		return domain.NodeAttempt{}, fmt.Errorf("implement activation missing execution plan")
	}

	ctx, cancelWorkers := context.WithCancelCause(ctx)
	defer cancelWorkers(nil)
	planNodes, err := e.ensurePlanNodesMaterializedLocked(ctx, run, act)
	if err != nil {
		return domain.NodeAttempt{}, err
	}

	// Preserve the run's first baseline across successive nodes/retries in the same repo.
	usedRepos := make(map[string]bool)
	if in.DisableWorktree && len(attempts) > 0 {
		allNodes, err := e.store.ListStagePlanNodesByRun(ctx, run.ID)
		if err != nil {
			return domain.NodeAttempt{}, err
		}
		attemptRepos := make(map[string]string, len(allNodes))
		for _, pn := range allNodes {
			attemptRepos[pn.ID] = effectivePlanNodeRepoKey(proj, act, pn.Spec)
		}
		for _, a := range attempts {
			if a.EffectiveStageKey() == domain.StageImplement {
				usedRepos[attemptRepos[a.PlanNodeID]] = true
			}
		}
	}
	in.PlanNodeTargetSteps = maps.Clone(in.PlanNodeTargetSteps)
	approvedPlan := e.latestApprovedPlanMarkdown(ctx, run.ID, task.AgreementVersion)
	defaultSOP := e.effectiveActivationSOP(ctx, run, domain.StageImplement, &act)

	// Implicit wait edges for exterior consumers of interior loop members.
	implicitLoopWaits := computeImplicitLoopWaits(act.ExecutionPlan.Nodes)

	targetedNodeKey := strings.TrimSpace(in.PlanNodeKey)
	if targetedNodeKey == "" &&
		len(act.ExecutionPlan.Nodes) == 1 &&
		act.ExecutionPlan.Nodes[0].EffectiveKind() == domain.PlanNodeKindSubSOP &&
		act.ExecutionPlan.Nodes[0].ForEach == nil {
		targetedNodeKey = act.ExecutionPlan.Nodes[0].ID
	}

	nodePromptOverrides := make(map[string]string)
	if strings.TrimSpace(in.PromptOverride) != "" {
		if targetedNodeKey != "" {
			nodePromptOverrides[targetedNodeKey] = strings.TrimSpace(in.PromptOverride)
		} else {
			for _, pn := range planNodes {
				if pn.ParentNodeKey == "" && pn.Status == domain.PlanNodeStatusPending {
					nodePromptOverrides[pn.NodeKey] = strings.TrimSpace(in.PromptOverride)
				}
			}
		}
	}

	isStepRetry := (in.Action == StageActionRetryStep || in.Action == StageActionReplayFromStep) &&
		in.TargetStepKey != "" && targetedNodeKey != ""
	dispatchTarget := targetedNodeKey
	for _, n := range planNodes {
		if n.NodeKey == targetedNodeKey && n.ParentNodeKey != "" {
			dispatchTarget = n.ParentNodeKey
			break
		}
	}
	singleStepOnly := isStepRetry && in.Action == StageActionRetryStep
	finalGateStepRetry := isStepRetry && targetedNodeKey == domain.SOPKeyFinalGate
	stepRetryConsumed := false
	modelOverrideConsumed := false

	if isStepRetry && !finalGateStepRetry {
		for i := range planNodes {
			if planNodes[i].NodeKey == targetedNodeKey && planNodes[i].Status != domain.PlanNodeStatusPending {
				planNodes[i].Status = domain.PlanNodeStatusPending
				planNodes[i].ErrorMessage = ""
				planNodes[i].UpdatedAt = time.Now().UTC()
				if err := e.store.UpdateStagePlanNode(ctx, planNodes[i]); err != nil {
					return domain.NodeAttempt{}, err
				}
				break
			}
		}
	}

	maxParallel := proj.EffectiveImplementMaxParallel()
	if act.ExecutionPlan.MaxParallel > 0 && act.ExecutionPlan.MaxParallel < maxParallel {
		maxParallel = act.ExecutionPlan.MaxParallel
	}
	if maxParallel < 1 {
		maxParallel = 1
	}

	var lastAttempt domain.NodeAttempt
	var blockingErr error
	var queueCancelled bool

	refreshNodes := func() ([]domain.StagePlanNode, error) {
		return e.store.ListStagePlanNodes(ctx, act.ID)
	}

	inFlight := make(map[string]domain.StagePlanNode)
	activeRepos := make(map[string]string)
	resultsCh := make(chan dagWorkerOutcome, maxParallel+4)
	var wg sync.WaitGroup
	stopDispatch := finalGateStepRetry
	requestedRetries := make(map[string]RunStageInput)
	var cascadeNodes map[string]bool
	// Pause ordinary dispatch after a worker failure. An explicit retry may still use a free slot.
	failedWorkers := make(map[string]error)
	retries := e.openDAGStepRetries(run.ID)
	canDispatch := func(key string) bool {
		if _, requested := requestedRetries[key]; requested {
			return true
		}
		return len(failedWorkers) == 0 && (!singleStepOnly || cascadeNodes[key] || (!stepRetryConsumed && key == dispatchTarget))
	}

	// The coordinator drains in-flight outcomes even after a write fails.
	saveNode := func(ctx context.Context, pn domain.StagePlanNode) bool {
		if err := e.store.UpdateStagePlanNode(ctx, pn); err != nil {
			blockingErr = errors.Join(blockingErr, fmt.Errorf("persist work package %s: %w", pn.NodeKey, err))
			stopDispatch = true
			return false
		}
		return true
	}

	var releases []func()
	holdWorkspaceUntilReceipt := func(release func()) {
		if release != nil {
			releases = append(releases, release)
		}
	}
	defer func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}()

	for {
		if ctx.Err() != nil && !stopDispatch {
			if blockingErr == nil {
				blockingErr = ctx.Err()
			}
			stopDispatch = true
		}

		recheckNeeded := false
		if !stopDispatch {
			planNodes, err = refreshNodes()
			if err != nil {
				if blockingErr == nil {
					blockingErr = err
				}
				stopDispatch = true
			} else {
				topByKey := make(map[string]*domain.StagePlanNode)
				childrenByParent := make(map[string][]*domain.StagePlanNode)
				var topList []*domain.StagePlanNode
				for i := range planNodes {
					pn := &planNodes[i]
					if pn.ParentNodeKey != "" {
						childrenByParent[pn.ParentNodeKey] = append(childrenByParent[pn.ParentNodeKey], pn)
						continue
					}
					if pn.NodeKey == domain.SOPKeyFinalGate {
						continue
					}
					topByKey[pn.NodeKey] = pn
					topList = append(topList, pn)
				}

				// Pass 1: handle synchronous DAG steps (when expression evaluation & checkpoints) on coordinator.
				env := buildPlanEnv(planNodes, 1)
				syncHandled := false
				whenPassed := make(map[string]bool)
				for _, pn := range topList {
					if pn.Status != domain.PlanNodeStatusPending {
						continue
					}
					if !canDispatch(pn.NodeKey) {
						continue
					}
					if _, running := inFlight[pn.NodeKey]; running {
						continue
					}
					if !isPlanNodeReadyLocked(pn, topByKey, implicitLoopWaits) {
						continue
					}

					now := time.Now().UTC()
					if strings.TrimSpace(pn.Spec.When) != "" {
						nodeEnv := buildPlanEnv(planNodes, pn.PassCount+1)
						condOK, condErr := domain.EvalBoolExpr(pn.Spec.When, nodeEnv)
						if condErr != nil {
							pn.Status = domain.PlanNodeStatusFailed
							pn.ErrorMessage = fmt.Sprintf("when 表达式执行失败: %v", condErr)
							pn.FinishedAt = &now
							pn.UpdatedAt = now
							if !saveNode(ctx, *pn) {
								break
							}
							if !pn.Spec.ContinueOnFailure {
								stopDispatch = true
							}
							syncHandled = true
							break
						}
						if !condOK {
							pn.Status = domain.PlanNodeStatusSkipped
							pn.FinishedAt = &now
							pn.UpdatedAt = now
							if !saveNode(ctx, *pn) {
								break
							}
							e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
								"event":    "plan_node_skipped",
								"stageKey": domain.StageImplement,
								"nodeKey":  pn.NodeKey,
								"message":  fmt.Sprintf("条件未满足，已跳过工作包「%s」", pn.Spec.Title),
							})
							syncHandled = true
							break
						}
						whenPassed[pn.NodeKey] = true
					}

					if pn.Spec.EffectiveKind() == domain.PlanNodeKindCheckpoint {
						if pn.HumanSignalJSON == "" {
							pn.Status = domain.PlanNodeStatusWaitingHuman
							if pn.StartedAt == nil {
								pn.StartedAt = &now
							}
							pn.UpdatedAt = now
							if !saveNode(ctx, *pn) {
								break
							}

							e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
								"event":    "plan_checkpoint_waiting",
								"stageKey": domain.StageImplement,
								"nodeKey":  pn.NodeKey,
								"message":  fmt.Sprintf("工作包「%s」暂停于阶段卡点，等待人工确认", pn.Spec.Title),
							})
							syncHandled = true
							break
						}
						var sig struct {
							Decision string `json:"decision"`
							Comment  string `json:"comment"`
						}
						_ = json.Unmarshal([]byte(pn.HumanSignalJSON), &sig)
						pn.OutputJSON = pn.HumanSignalJSON
						pn.PassCount++
						pn.FinishedAt = &now
						pn.UpdatedAt = now
						if strings.EqualFold(sig.Decision, "approve") {
							pn.Status = domain.PlanNodeStatusSucceeded
						} else {
							pn.Status = domain.PlanNodeStatusFailed
							pn.ErrorMessage = sig.Comment
							if !pn.Spec.ContinueOnFailure {
								stopDispatch = true
							}
						}
						if !saveNode(ctx, *pn) {
							break
						}
						syncHandled = true
						break
					}
				}
				if syncHandled {
					continue
				}

				// Pass 2: dispatch independent pending executable nodes across distinct repositories concurrently.
				for !stopDispatch && len(inFlight) < maxParallel {
					var target *domain.StagePlanNode
					var targetRepoLock string
					var targetEffRepo string
					for _, pn := range topList {
						if pn.Status != domain.PlanNodeStatusPending {
							continue
						}
						if !canDispatch(pn.NodeKey) {
							continue
						}
						if _, running := inFlight[pn.NodeKey]; running {
							continue
						}
						if !isPlanNodeReadyLocked(pn, topByKey, implicitLoopWaits) {
							continue
						}
						if pn.Spec.EffectiveKind() == domain.PlanNodeKindCheckpoint {
							continue
						}
						if strings.TrimSpace(pn.Spec.When) != "" && !whenPassed[pn.NodeKey] {
							continue
						}
						effRepo := effectivePlanNodeRepoKey(proj, act, pn.Spec)
						rLock := repoLockKey(effRepo)
						if in.DisableWorktree {
							dir := run.WorkspacePath
							if rw, ok := run.RepoWorkspaces[effRepo]; ok {
								dir = rw.WorkspacePath
							} else if entry, ok := proj.FindRepo(effRepo); ok {
								dir = entry.Path
							}
							rLock = workspaceDir(run.RunnerID, dir)
						}
						if _, busy := activeRepos[rLock]; busy {
							continue
						}
						target = pn
						targetRepoLock = rLock
						targetEffRepo = effRepo
						break
					}
					if target == nil {
						break
					}

					now := time.Now().UTC()
					workDir, baseCommit, wsErr := e.resolvePlanNodeWorkspaceLocked(ctx, proj, &run, targetEffRepo, in.DisableWorktree)
					if wsErr != nil {
						target.Status = domain.PlanNodeStatusFailed
						target.ErrorMessage = wsErr.Error()
						target.FinishedAt = &now
						target.UpdatedAt = now
						if !saveNode(ctx, *target) {
							break
						}
						if !target.Spec.ContinueOnFailure {
							if blockingErr == nil {
								blockingErr = wsErr
							}
							stopDispatch = true
						}
						recheckNeeded = true
						break
					}

					workerInput := RunStageInput{Action: StageActionStart}
					if isStepRetry && !stepRetryConsumed && target.NodeKey == dispatchTarget {
						workerInput.Action = in.Action
						workerInput.TargetStepKey = in.TargetStepKey
						workerInput.LatestCheckCommands = in.LatestCheckCommands
						stepRetryConsumed = true
					} else if stepKey, ok := in.PlanNodeTargetSteps[target.NodeKey]; ok && stepKey != "" {
						workerInput.Action = StageActionReplayFromStep
						workerInput.TargetStepKey = stepKey
						delete(in.PlanNodeTargetSteps, target.NodeKey)
					}
					workerInput.PromptOverride = nodePromptOverrides[target.NodeKey]
					delete(nodePromptOverrides, target.NodeKey)
					if !modelOverrideConsumed && (target.NodeKey == dispatchTarget || targetedNodeKey == "") {
						workerInput.ModelAlias = in.ModelAlias
						workerInput.ModelOverride = in.ModelOverride
						modelOverrideConsumed = true
					}

					target.Status = domain.PlanNodeStatusRunning
					if target.StartedAt == nil {
						target.StartedAt = &now
					}
					target.ErrorMessage = ""
					target.UpdatedAt = now
					if !saveNode(ctx, *target) {
						break
					}

					e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
						"event":    "plan_node_started",
						"stageKey": domain.StageImplement,
						"nodeKey":  target.NodeKey,
						"repoKey":  targetEffRepo,
						"message":  fmt.Sprintf("开始执行工作包「%s」（模板：%s）", target.Spec.Title, target.Spec.EffectiveSOPKey()),
					})

					upstreamOuts := collectUpstreamOutputs(target.Spec.Needs, topByKey)
					nodeCopy := *target
					runSnap := cloneRunForWorker(run)
					inFlight[nodeCopy.NodeKey] = nodeCopy
					activeRepos[targetRepoLock] = nodeCopy.NodeKey

					if retry, ok := requestedRetries[target.NodeKey]; ok {
						workerInput = retry
						delete(requestedRetries, target.NodeKey)
					}

					firstInRepo := !usedRepos[targetEffRepo]
					nodeEnv := env
					if nodeCopy.Spec.ForEach != nil && nodeCopy.PassCount > 0 {
						nodeEnv = buildPlanEnv(planNodes, nodeCopy.PassCount+1)
					}
					var children []*domain.StagePlanNode
					for _, child := range childrenByParent[nodeCopy.NodeKey] {
						cp := *child
						children = append(children, &cp)
					}
					wg.Add(1)
					go func() {
						defer wg.Done()
						out := dagWorkerOutcome{node: nodeCopy, repoLock: targetRepoLock, isForEach: nodeCopy.Spec.ForEach != nil}
						defer func() {
							if r := recover(); r != nil {
								out.err = fmt.Errorf("panic in DAG worker %s: %v", nodeCopy.NodeKey, r)
							}
							resultsCh <- out
						}()
						if in.DisableWorktree {
							release, waited, err := e.acquireSharedWorkspace(ctx, runSnap, task, workDir, targetEffRepo, nodeCopy.NodeKey)
							if err != nil {
								if errors.Is(err, ErrWorkspaceBusy) {
									cancelWorkers(err)
								}
								out.err, out.queueCancelled = err, waited
								return
							}
							out.releaseWorkspace = release
							out.baseCommit, out.branch, out.err = e.reanchorSharedWorkspaceLocked(ctx, runSnap, workDir, targetEffRepo, nodeCopy.NodeKey, baseCommit, waited || firstInRepo)
							if out.err != nil {
								return
							}
							baseCommit = out.baseCommit
						}
						if out.isForEach {
							out.attempt, out.err = e.executeForEachPlanNodeLocked(ctx, proj, task, runSnap, act, &out.node, children, nodeEnv, defaultSOP, approvedPlan, upstreamOuts, workDir, baseCommit, in, targetedNodeKey)
						} else {
							out.stageRes, out.err = e.executeSubSOPPlanNode(ctx, proj, task, runSnap, act, nodeCopy, defaultSOP, approvedPlan, upstreamOuts, workDir, baseCommit, workerInput)
							out.attempt = out.stageRes.FinalAttempt
						}
					}()
				}
			}
		}

		if len(inFlight) == 0 {
			if recheckNeeded && !stopDispatch {
				continue
			}
			break
		}

		var out dagWorkerOutcome
		select {
		case req := <-retries.requests:
			if stopDispatch || ctx.Err() != nil {
				req.reply <- ErrRunBusy
				continue
			}
			retry, retryErr := e.prepareParallelStepRetry(ctx, act, req.input, inFlight)
			if retryErr == nil {
				requestedRetries[retry.PlanNodeKey] = retry
				if singleStepOnly {
					// The original request still runs just its selected step. The joined retry
					// may continue through its own dependents once their dependencies pass.
					affected := computeAffectedPlanNodeKeys(planNodes, []string{retry.PlanNodeKey}, true)
					if cascadeNodes == nil {
						cascadeNodes = affected
					} else {
						maps.Copy(cascadeNodes, affected)
					}
				}
			}
			req.reply <- retryErr
			continue
		case out = <-resultsCh:
		}
		holdWorkspaceUntilReceipt(out.releaseWorkspace)
		delete(inFlight, out.node.NodeKey)
		delete(activeRepos, out.repoLock)
		delete(failedWorkers, out.node.NodeKey)
		if out.attempt.ID != "" {
			lastAttempt = out.attempt
		}

		wCtx, wCancel := boundedWriteCtx(ctx)
		queueCancelled = queueCancelled || out.queueCancelled
		if errors.Is(context.Cause(ctx), errSwitchToWorktree) {
			out.node.Status = domain.PlanNodeStatusPending
			out.node.StartedAt, out.node.FinishedAt = nil, nil
			out.node.ErrorMessage = ""
			saveNode(wCtx, out.node)
			wCancel()
			stopDispatch = true
			continue
		}
		if out.baseCommit != "" {
			key := effectivePlanNodeRepoKey(proj, act, out.node.Spec)
			dir := run.WorkspacePath
			if rw, ok := run.RepoWorkspaces[key]; ok {
				dir = rw.WorkspacePath
			}
			usedRepos[key] = true
			if err := e.saveWorkspaceAnchor(wCtx, &run, dir, key, out.baseCommit, out.branch); err != nil {
				blockingErr, stopDispatch = err, true
			}
		}
		if out.isForEach {
			if out.err != nil {
				out.node.Status, out.node.ErrorMessage, out.node.UpdatedAt = domain.PlanNodeStatusFailed, out.err.Error(), time.Now().UTC()
				saveNode(wCtx, out.node)
				blockingErr, stopDispatch = errors.Join(blockingErr, out.err), true
			} else if out.node.Status == domain.PlanNodeStatusWaitingHuman {
				// Leave stopDispatch=false so independent packages can finish while dependents wait.
			} else if out.node.Status == domain.PlanNodeStatusFailed && !out.node.Spec.ContinueOnFailure {
				stopDispatch = true
			}
			wCancel()
			continue
		}

		pn := out.node
		finishedAt := time.Now().UTC()
		singleStepPartial := singleStepOnly &&
			out.node.NodeKey == targetedNodeKey &&
			out.err == nil &&
			out.stageRes.Outcome == StageOutcomeBlocked &&
			!out.stageRes.AllStepsSatisfied &&
			out.stageRes.FinalAttempt.Status == domain.NodeStatusSucceeded
		waitingHuman := out.err == nil && out.stageRes.Outcome == StageOutcomeNeedsHuman
		outMap := buildPlanNodeOutputMap(out.stageRes, out.err)
		if outBytes, mErr := json.Marshal(outMap); mErr == nil {
			pn.OutputJSON = string(outBytes)
		}
		if waitingHuman {
			pn.Status = domain.PlanNodeStatusWaitingHuman
			pn.ErrorMessage = strings.TrimSpace(out.stageRes.ErrorMessage)
			if pn.ErrorMessage == "" {
				pn.ErrorMessage = "工作包等待人工仲裁"
			}
			pn.UpdatedAt = finishedAt
			saveNode(wCtx, pn)
			wCancel()
			continue
		}
		if !singleStepPartial {
			pn.PassCount++
		}
		pn.FinishedAt = &finishedAt
		pn.UpdatedAt = finishedAt

		if singleStepPartial {
			pn.Status = domain.PlanNodeStatusPending
			pn.ErrorMessage = out.stageRes.ErrorMessage
			if pn.ErrorMessage == "" {
				pn.ErrorMessage = "单步已完成，工作包内仍有后续步骤待执行"
			}
			saveNode(wCtx, pn)
			wCancel()
			continue
		}

		nodeFailed := out.err != nil || out.stageRes.Outcome != StageOutcomeCompleted
		if nodeFailed {
			errMsg := out.stageRes.ErrorMessage
			if errMsg == "" && out.err != nil {
				errMsg = out.err.Error()
			}
			if errors.Is(out.err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
				errMsg = cancelReasonMessage(ctx, out.err, "")
			}
			pn.Status = domain.PlanNodeStatusFailed
			pn.ErrorMessage = errMsg
		} else {
			pn.Status = domain.PlanNodeStatusSucceeded
			pn.ErrorMessage = ""
			if singleStepOnly && out.node.NodeKey == targetedNodeKey {
				saveNode(wCtx, pn)
				wCancel()
				continue
			}
		}

		if pn.Spec.Loop != nil && ctx.Err() == nil {
			if !saveNode(wCtx, pn) {
				wCancel()
				continue
			}
			planNodesAfter, err := e.store.ListStagePlanNodes(wCtx, act.ID)
			if err != nil {
				blockingErr, stopDispatch = err, true
				wCancel()
				continue
			}
			loopEnv := buildPlanEnv(planNodesAfter, pn.PassCount)
			untilMet, uErr := domain.EvalBoolExpr(pn.Spec.Loop.Until, loopEnv)
			if uErr != nil {
				pn.Status = domain.PlanNodeStatusFailed
				pn.ErrorMessage = fmt.Sprintf("loop.until 表达式执行失败: %v", uErr)
				saveNode(wCtx, pn)
				if !pn.Spec.ContinueOnFailure {
					stopDispatch = true
				}
				wCancel()
				continue
			}
			if untilMet && !nodeFailed {
				pn.Status = domain.PlanNodeStatusSucceeded
				pn.ErrorMessage = ""
				saveNode(wCtx, pn)
				wCancel()
				continue
			}
			maxIter := pn.Spec.Loop.MaxIterations
			if maxIter <= 0 {
				maxIter = 3
			}
			if pn.PassCount >= maxIter {
				pn.Status = domain.PlanNodeStatusLoopExhausted
				pn.ErrorMessage = fmt.Sprintf("达到最大循环次数 %d 仍未满足退出条件 (%s)", maxIter, pn.Spec.Loop.Until)
				saveNode(wCtx, pn)
				if !pn.Spec.ContinueOnFailure {
					stopDispatch = true
				}
				wCancel()
				continue
			}

			rangeSet := computeLoopRangeInRuntime(act.ExecutionPlan.Nodes, pn.Spec.Loop.BackTo, pn.NodeKey)
			feedback := fmt.Sprintf("循环反馈（第 %d/%d 轮未满足退出条件：%s）：%s", pn.PassCount, maxIter, pn.Spec.Loop.Until, pn.ErrorMessage)
			staleReason := fmt.Sprintf("循环第 %d 轮未通过，准备第 %d 轮修复", pn.PassCount, pn.PassCount+1)
			for idx := range planNodesAfter {
				m := &planNodesAfter[idx]
				if m.ParentNodeKey != "" || !rangeSet[m.NodeKey] {
					continue
				}
				rec := domain.NodePassRecord{
					Pass:    m.PassCount,
					Status:  m.Status,
					Output:  parseJSONObject(m.OutputJSON),
					Error:   m.ErrorMessage,
					EndedAt: finishedAt,
				}
				if m.StartedAt != nil {
					rec.StartedAt = *m.StartedAt
				} else {
					rec.StartedAt = finishedAt
				}
				m.PassHistory = append(m.PassHistory, rec)
				m.Status = domain.PlanNodeStatusPending
				m.ErrorMessage, m.OutputJSON = "", ""
				m.StartedAt = nil
				m.FinishedAt = nil
				if m.Spec.EffectiveKind() == domain.PlanNodeKindCheckpoint {
					m.HumanSignalJSON = ""
				}
				m.UpdatedAt = finishedAt
				if err := e.store.MarkAttemptsStaleByPlanNode(wCtx, act.ID, m.ID, staleReason); err != nil {
					blockingErr, stopDispatch = err, true
					break
				}
				if !saveNode(wCtx, *m) {
					break
				}
				nodePromptOverrides[m.NodeKey] = feedback
			}
			if blockingErr != nil {
				wCancel()
				continue
			}
			e.emitRunSystemEvent(wCtx, run.ID, "", map[string]any{
				"event":    "plan_loop_restarted",
				"stageKey": domain.StageImplement,
				"nodeKey":  pn.NodeKey,
				"pass":     pn.PassCount,
				"message":  fmt.Sprintf("工作包「%s」第 %d/%d 轮未满足退出条件，回退至「%s」继续修复…", pn.Spec.Title, pn.PassCount, maxIter, pn.Spec.Loop.BackTo),
			})
			wCancel()
			continue
		}

		saveNode(wCtx, pn)
		wCancel()
		if nodeFailed && !pn.Spec.ContinueOnFailure {
			failedWorkers[pn.NodeKey] = out.err
		}
	}

	e.closeDAGStepRetries(run.ID)
	wg.Wait()

	if errors.Is(context.Cause(ctx), errSwitchToWorktree) {
		return lastAttempt, ctx.Err()
	}
	finalCtx, finalCancel := boundedWriteCtx(ctx)
	defer finalCancel()

	// Re-fetch all plan nodes to evaluate final DAG state & optional _final_gate.
	planNodes, err = e.store.ListStagePlanNodes(finalCtx, act.ID)
	if err != nil {
		return lastAttempt, err
	}

	finished := time.Now().UTC()
	if ctx.Err() != nil {
		if blockingErr == nil {
			blockingErr = ctx.Err()
		}
		for i := range planNodes {
			if planNodes[i].Status == domain.PlanNodeStatusRunning {
				planNodes[i].Status = domain.PlanNodeStatusFailed
				if planNodes[i].ErrorMessage == "" {
					planNodes[i].ErrorMessage = ctx.Err().Error()
				}
				planNodes[i].FinishedAt = &finished
				planNodes[i].UpdatedAt = finished
				saveNode(finalCtx, planNodes[i])
			}
		}
	}

	for _, pn := range planNodes {
		if blockingErr == nil {
			blockingErr = failedWorkers[pn.NodeKey]
		}
	}
	hasBlockingFailure := blockingErr != nil || ctx.Err() != nil
	hasWaitingHuman := false
	var failureSummary string
	if blockingErr != nil {
		failureSummary = blockingErr.Error()
	}
	for _, pn := range planNodes {
		if pn.ParentNodeKey != "" || pn.NodeKey == domain.SOPKeyFinalGate {
			continue
		}
		if pn.Status == domain.PlanNodeStatusWaitingHuman {
			hasWaitingHuman = true
		}
		if (pn.Status == domain.PlanNodeStatusLoopExhausted || pn.Status == domain.PlanNodeStatusFailed) && !pn.Spec.ContinueOnFailure {
			hasBlockingFailure = true
			if failureSummary == "" {
				failureSummary = pn.ErrorMessage
			}
		}
	}
	if hasWaitingHuman && !hasBlockingFailure {
		act.Status = domain.NodeStatusWaitingHuman
		act.UpdatedAt = finished
		run.Status = domain.RunStatusWaitingHuman
		run.UpdatedAt = finished
		task.Status = domain.TaskStatusWaitingHuman
		task.UpdatedAt = finished
		if err := e.persistStageState(finalCtx, act, run, task.Status); err != nil {
			return lastAttempt, err
		}
		e.emitRunSystemEvent(finalCtx, run.ID, lastAttempt.ID, map[string]any{
			"event":    "stage_waiting_human",
			"stageKey": domain.StageImplement,
			"message":  "工作包等待人工仲裁，请在对应工作包步骤卡片完成裁决或补充指令",
		})
		e.notifyEntityChanged("run", run.ID, run.ProjectID, "updated")
		return lastAttempt, nil
	}
	for _, pn := range planNodes {
		if pn.ParentNodeKey != "" || pn.NodeKey == domain.SOPKeyFinalGate {
			continue
		}
		if pn.Status == domain.PlanNodeStatusPending && !hasBlockingFailure {
			if singleStepOnly && stepRetryConsumed {
				act.Status, act.UpdatedAt = domain.NodeStatusBlocked, finished
				run.Status, run.UpdatedAt = domain.RunStatusPending, finished
				return lastAttempt, e.persistStageState(finalCtx, act, run, domain.TaskStatusImplementing)
			}
			hasBlockingFailure = true
			if failureSummary == "" {
				if pn.ErrorMessage != "" {
					failureSummary = pn.ErrorMessage
				} else {
					failureSummary = fmt.Sprintf("工作包「%s」因前置依赖未完成被阻塞", pn.Spec.Title)
				}
			}
		}
	}

	if hasBlockingFailure {
		act.Status = domain.NodeStatusBlocked
		isCanceled := queueCancelled || errors.Is(blockingErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled)
		if errors.Is(context.Cause(ctx), ErrWorkspaceBusy) {
			isCanceled = false
			blockingErr = context.Cause(ctx)
			failureSummary = blockingErr.Error()
		}
		if isCanceled {
			run.Status = domain.RunStatusCancelled
			failureSummary = cancelReasonMessage(ctx, blockingErr, "")
			if queueCancelled {
				failureSummary = "已取消目录排队等待"
			}
		} else {
			run.Status = domain.RunStatusFailed
		}
		act.UpdatedAt = finished
		run.UpdatedAt = finished
		task.Status = domain.TaskStatusImplementing
		if isCanceled {
			task.Status = domain.TaskStatusCancelled
		}
		task.UpdatedAt = finished
		if err := e.persistStageState(finalCtx, act, run, task.Status); err != nil {
			return lastAttempt, err
		}
		evName := "stage_blocked"
		if isCanceled {
			evName = "stage_stopped"
		}
		e.emitRunSystemEvent(finalCtx, run.ID, lastAttempt.ID, map[string]any{
			"event":    evName,
			"stageKey": domain.StageImplement,
			"message":  failureSummary,
		})
		e.notifyEntityChanged("run", run.ID, run.ProjectID, "updated")
		return lastAttempt, blockingErr
	}

	// Run automatic _final_gate SOP if frozen onto this activation.
	if fgSOP, hasFG := act.SubSOPSnapshots[domain.SOPKeyFinalGate]; hasFG && len(fgSOP.Steps) > 0 {
		if singleStepOnly && !finalGateStepRetry && len(cascadeNodes) == 0 {
			fgPN, getErr := e.store.GetStagePlanNodeByKey(finalCtx, act.ID, domain.SOPKeyFinalGate)
			if getErr != nil && !errors.Is(getErr, repo.ErrNotFound) {
				return lastAttempt, getErr
			}
			if getErr != nil || fgPN.Status != domain.PlanNodeStatusSucceeded {
				act.Status = domain.NodeStatusBlocked
				act.UpdatedAt = finished
				run.Status = domain.RunStatusPending
				run.UpdatedAt = finished
				task.Status = domain.TaskStatusImplementing
				task.UpdatedAt = finished
				if err := e.persistStageState(finalCtx, act, run, task.Status); err != nil {
					return lastAttempt, err
				}
				e.emitRunSystemEvent(finalCtx, run.ID, lastAttempt.ID, map[string]any{
					"event":      "stage_blocked",
					"stageKey":   domain.StageImplement,
					"failedStep": domain.SOPKeyFinalGate,
					"message":    "当前步骤已完成，项目最终门禁待执行",
				})
				return lastAttempt, nil
			}
		}
		fgAction := StageActionStart
		fgStepKey, fgPrompt, fgAlias := "", "", ""
		var fgModelOvr *domain.ModelSpec
		if finalGateStepRetry {
			fgAction = in.Action
			fgStepKey = in.TargetStepKey
			fgPrompt = strings.TrimSpace(in.PromptOverride)
			fgAlias = in.ModelAlias
			fgModelOvr = in.ModelOverride
		}
		fgAtt, fgErr := e.executeFinalGateNodeLocked(ctx, proj, task, &run, act, fgSOP, approvedPlan, planNodes, in.DisableWorktree, usedRepos, fgAction, fgStepKey, fgPrompt, fgAlias, fgModelOvr, holdWorkspaceUntilReceipt)
		if fgAtt.ID != "" {
			lastAttempt = fgAtt
		}
		if fgErr != nil {
			if errors.Is(context.Cause(ctx), errSwitchToWorktree) {
				return lastAttempt, ctx.Err()
			}
			errCtx, errCancel := boundedWriteCtx(ctx)
			defer errCancel()
			act.Status = domain.NodeStatusBlocked
			act.UpdatedAt = finished
			isCanceled := errors.Is(fgErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled)
			if isCanceled {
				run.Status = domain.RunStatusCancelled
			} else {
				run.Status = domain.RunStatusFailed
			}
			run.UpdatedAt = finished
			if isCanceled {
				task.Status = domain.TaskStatusCancelled
			}
			if err := e.persistStageState(errCtx, act, run, task.Status); err != nil {
				return lastAttempt, err
			}
			if isCanceled {
				e.emitRunSystemEvent(errCtx, run.ID, lastAttempt.ID, map[string]any{
					"event":    "stage_stopped",
					"stageKey": domain.StageImplement,
					"message":  cancelReasonMessage(ctx, fgErr, ""),
				})
			}
			e.notifyEntityChanged("run", run.ID, run.ProjectID, "updated")
			return lastAttempt, fgErr
		}
		finalCancel()
		finalCtx, finalCancel = boundedWriteCtx(ctx)
		defer finalCancel()
		fgPN, getErr := e.store.GetStagePlanNodeByKey(finalCtx, act.ID, domain.SOPKeyFinalGate)
		if getErr != nil {
			return lastAttempt, getErr
		}
		if fgPN.Status != domain.PlanNodeStatusSucceeded {
			if fgPN.Status == domain.PlanNodeStatusWaitingHuman {
				act.Status = domain.NodeStatusWaitingHuman
				act.UpdatedAt = finished
				run.Status = domain.RunStatusWaitingHuman
				run.UpdatedAt = finished
				task.Status = domain.TaskStatusWaitingHuman
				task.UpdatedAt = finished
				if err := e.persistStageState(finalCtx, act, run, task.Status); err != nil {
					return lastAttempt, err
				}
				e.emitRunSystemEvent(finalCtx, run.ID, lastAttempt.ID, map[string]any{
					"event":    "stage_waiting_human",
					"stageKey": domain.StageImplement,
					"stepKey":  domain.SOPKeyFinalGate,
					"message":  fgPN.ErrorMessage,
				})
				e.notifyEntityChanged("run", run.ID, run.ProjectID, "updated")
				return lastAttempt, nil
			}
			act.Status = domain.NodeStatusBlocked
			act.UpdatedAt = finished
			run.Status = domain.RunStatusFailed
			if fgPN.Status == domain.PlanNodeStatusPending {
				run.Status = domain.RunStatusPending
			}
			run.UpdatedAt = finished
			if err := e.persistStageState(finalCtx, act, run, domain.TaskStatusImplementing); err != nil {
				return lastAttempt, err
			}
			e.emitRunSystemEvent(finalCtx, run.ID, lastAttempt.ID, map[string]any{
				"event":      "stage_blocked",
				"stageKey":   domain.StageImplement,
				"failedStep": domain.SOPKeyFinalGate,
				"message":    fgPN.ErrorMessage,
			})
			return lastAttempt, nil
		}
	}

	// Aggregate all fresh evidence across this activation and publish ONE unified DeliveryReceipt!
	return e.finalizeImplementDAGReceiptLocked(ctx, proj, task, run, act, lastAttempt)
}

func (e *Engine) ensurePlanNodesMaterializedLocked(ctx context.Context, run domain.Run, act domain.NodeActivation) ([]domain.StagePlanNode, error) {
	existing, err := e.store.ListStagePlanNodes(ctx, act.ID)
	if err != nil {
		return nil, err
	}
	if len(existing) > 0 {
		return existing, nil
	}
	batches, err := domain.ComputePlanBatches(act.ExecutionPlan.Nodes)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	out := make([]domain.StagePlanNode, 0, len(act.ExecutionPlan.Nodes))
	for _, spec := range act.ExecutionPlan.Nodes {
		pn := domain.StagePlanNode{
			ID:           uuid.NewString(),
			ActivationID: act.ID,
			RunID:        run.ID,
			StageKey:     domain.StageImplement,
			NodeKey:      spec.ID,
			Spec:         spec,
			BatchIndex:   batches[spec.ID],
			Status:       domain.PlanNodeStatusPending,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := e.store.CreateStagePlanNode(ctx, pn); err != nil {
			return nil, err
		}
		out = append(out, pn)
	}
	return out, nil
}

func resolvePlanNodeSOP(act domain.NodeActivation, pn domain.StagePlanNode, defaultSOP domain.StageSOP) domain.StageSOP {
	if sub, ok := act.SubSOPSnapshots[pn.Spec.EffectiveSOPKey()]; ok && len(sub.Steps) > 0 {
		return sub
	}
	if pn.NodeKey == domain.SOPKeyFinalGate {
		if fg, ok := act.SubSOPSnapshots[domain.SOPKeyFinalGate]; ok && len(fg.Steps) > 0 {
			return fg
		}
	}
	return defaultSOP
}

func (e *Engine) resolveStageStepRetryTargetLocked(
	ctx context.Context,
	run domain.Run,
	act domain.NodeActivation,
	stageKey domain.StageKey,
	planNodeKey string,
) (*domain.StagePlanNode, []domain.StagePlanNode, domain.StageSOP, error) {
	if stageKey != domain.StageImplement || act.ExecutionPlan == nil || len(act.ExecutionPlan.Nodes) == 0 {
		if strings.TrimSpace(planNodeKey) != "" {
			return nil, nil, domain.StageSOP{}, fmt.Errorf("%w: 当前阶段未启用工作包编排，不能指定 planNodeKey", ErrInvalidAdvance)
		}
		return nil, nil, e.effectiveActivationSOP(ctx, run, stageKey, &act), nil
	}

	allPNs, err := e.store.ListStagePlanNodes(ctx, act.ID)
	if err != nil {
		return nil, nil, domain.StageSOP{}, err
	}
	if len(allPNs) == 0 {
		return nil, nil, domain.StageSOP{}, fmt.Errorf("%w: 当前工作包执行记录尚未初始化", ErrInvalidAdvance)
	}

	key := strings.TrimSpace(planNodeKey)
	if key == "" {
		if len(act.ExecutionPlan.Nodes) == 1 &&
			act.ExecutionPlan.Nodes[0].EffectiveKind() == domain.PlanNodeKindSubSOP &&
			act.ExecutionPlan.Nodes[0].ForEach == nil {
			key = act.ExecutionPlan.Nodes[0].ID
		} else {
			return nil, nil, domain.StageSOP{}, fmt.Errorf("%w: 当前包含多个工作包，重试步骤必须指定工作包 (planNodeKey)", ErrInvalidAdvance)
		}
	}

	var targetPN *domain.StagePlanNode
	for i := range allPNs {
		if allPNs[i].NodeKey == key {
			cp := allPNs[i]
			targetPN = &cp
			break
		}
	}
	if targetPN == nil {
		return nil, nil, domain.StageSOP{}, fmt.Errorf("%w: 工作包 %q 不存在", ErrInvalidAdvance, key)
	}
	if targetPN.Spec.ForEach != nil {
		return nil, nil, domain.StageSOP{}, fmt.Errorf("%w: forEach 扇出工作包请使用整包重试", ErrInvalidAdvance)
	}
	if targetPN.Spec.EffectiveKind() == domain.PlanNodeKindCheckpoint {
		return nil, nil, domain.StageSOP{}, fmt.Errorf("%w: 阶段人工卡点不支持按步骤重试", ErrInvalidAdvance)
	}
	if targetPN.NodeKey == domain.SOPKeyFinalGate {
		for _, pn := range allPNs {
			if pn.ParentNodeKey != "" || pn.NodeKey == domain.SOPKeyFinalGate {
				continue
			}
			settled := pn.Status == domain.PlanNodeStatusSucceeded ||
				pn.Status == domain.PlanNodeStatusSkipped ||
				(pn.Status == domain.PlanNodeStatusFailed && pn.Spec.ContinueOnFailure)
			if !settled {
				return nil, nil, domain.StageSOP{}, fmt.Errorf("%w: 前置工作包「%s」尚未完成，暂不能单独重试项目最终门禁", ErrInvalidAdvance, pn.NodeKey)
			}
		}
		if fg, ok := act.SubSOPSnapshots[domain.SOPKeyFinalGate]; !ok || len(fg.Steps) == 0 {
			return nil, nil, domain.StageSOP{}, fmt.Errorf("%w: 当前未配置可用的项目最终门禁 SOP", ErrInvalidAdvance)
		}
	}

	defaultSOP := e.effectiveActivationSOP(ctx, run, stageKey, &act)
	sop := resolvePlanNodeSOP(act, *targetPN, defaultSOP)
	return targetPN, allPNs, sop, nil
}

func (e *Engine) resetPlanNodeAndDownstreamForStepRetryLocked(
	ctx context.Context,
	run domain.Run,
	act domain.NodeActivation,
	targetPN *domain.StagePlanNode,
	allPNs []domain.StagePlanNode,
	staleReason string,
) error {
	return e.store.WithTransaction(ctx, func(tx repo.Store) error {
		return resetPlanNodeForStepRetry(ctx, tx, run, act, targetPN, allPNs, staleReason)
	})
}

func resetPlanNodeForStepRetry(ctx context.Context, tx repo.Store, run domain.Run, act domain.NodeActivation, targetPN *domain.StagePlanNode, allPNs []domain.StagePlanNode, staleReason string) error {
	now := time.Now().UTC()
	targetCopy := *targetPN
	targetCopy.SourcePlanNodeID = ""
	targetCopy.Status = domain.PlanNodeStatusPending
	targetCopy.ErrorMessage = ""
	targetCopy.OutputJSON = ""
	targetCopy.StartedAt = nil
	targetCopy.FinishedAt = nil
	targetCopy.UpdatedAt = now
	if err := tx.UpdateStagePlanNode(ctx, targetCopy); err != nil {
		return err
	}

	if targetCopy.NodeKey != domain.SOPKeyFinalGate {
		affected := computeAffectedPlanNodeKeys(allPNs, []string{targetCopy.NodeKey}, true)
		if parent := targetCopy.ParentNodeKey; parent != "" {
			downstream := computeAffectedPlanNodeKeys(allPNs, []string{parent}, true)
			for _, n := range allPNs {
				if n.ParentNodeKey != parent && downstream[n.NodeKey] {
					affected[n.NodeKey] = true
				}
			}
		}
		delete(affected, targetCopy.NodeKey)
		for i := range allPNs {
			n := allPNs[i]
			if !affected[n.NodeKey] {
				continue
			}
			if err := tx.MarkAttemptsStaleByPlanNode(ctx, act.ID, n.ID, staleReason); err != nil {
				return err
			}
			n.SourcePlanNodeID = ""
			n.Status = domain.PlanNodeStatusPending
			n.ErrorMessage = ""
			n.OutputJSON = ""
			n.HumanSignalJSON = ""
			n.StartedAt = nil
			n.FinishedAt = nil
			n.UpdatedAt = now
			if err := tx.UpdateStagePlanNode(ctx, n); err != nil {
				return err
			}
		}
	}

	return invalidateDownstreamLocked(ctx, tx, run, domain.StageImplement, staleReason, false)
}

func (e *Engine) executeSubSOPPlanNode(
	ctx context.Context,
	proj domain.Project,
	task domain.Task,
	run domain.Run,
	act domain.NodeActivation,
	pn domain.StagePlanNode,
	defaultSOP domain.StageSOP,
	approvedPlan string,
	upstreamOutputs map[string]map[string]any,
	workDir string,
	baseCommit string,
	retry RunStageInput,
) (StageResult, error) {
	sop := resolvePlanNodeSOP(act, pn, defaultSOP)
	if len(retry.LatestCheckCommands) > 0 {
		sop.Steps = slices.Clone(sop.Steps)
		for i := range sop.Steps {
			if sop.Steps[i].Key == retry.TargetStepKey && sop.Steps[i].Kind == domain.StepKindCheck {
				sop.Steps[i].Commands = retry.LatestCheckCommands
			}
		}
	}

	if strings.TrimSpace(workDir) == "" {
		workDir = run.WorkspacePath
	}
	if strings.TrimSpace(baseCommit) == "" {
		baseCommit = run.BaseCommit
	}

	return e.stageExecutor.ExecuteStage(ctx, StageInvocation{
		Project:                proj,
		Task:                   task,
		Run:                    run,
		Activation:             act,
		StageKey:               domain.StageImplement,
		SOP:                    sop,
		WorkspaceMode:          WorkspaceModeWritable,
		WorkspacePath:          workDir,
		EffectiveWorkspacePath: workDir,
		BaseCommitOverride:     baseCommit,
		PlanNodeID:             pn.ID,
		PlanNodeKey:            pn.NodeKey,
		PlanNodeSpec:           &pn.Spec,
		UpstreamOutputs:        upstreamOutputs,
		ItemPayloadJSON:        pn.ItemPayloadJSON,
		ItemIndex:              pn.ItemIndex,
		Action:                 retry.Action,
		TargetStepKey:          retry.TargetStepKey,
		PromptOverride:         retry.PromptOverride,
		ApprovedPlanMD:         approvedPlan,
		ModelAlias:             retry.ModelAlias,
		ModelOverride:          retry.ModelOverride,
		TriggeredBy:            "dag_node",
	})
}

func (e *Engine) resolvePlanNodeWorkspaceLocked(ctx context.Context, proj domain.Project, run *domain.Run, repoKey string, disableWorktree bool) (string, string, error) {
	if len(proj.Repos) == 0 {
		return run.WorkspacePath, run.BaseCommit, nil
	}
	repoKey = strings.TrimSpace(repoKey)
	if repoKey == "" {
		if len(run.RepoWorkspaces) == 1 {
			for k := range run.RepoWorkspaces {
				repoKey = k
			}
		} else {
			repoKey = strings.TrimSpace(proj.PrimaryRepoName())
		}
	}
	if ws, ok := run.RepoWorkspaces[repoKey]; ok && ws.WorkspacePath != "" {
		return ws.WorkspacePath, ws.BaseCommit, nil
	}
	repoEntry, found := proj.FindRepo(repoKey)
	if !found || strings.TrimSpace(repoEntry.Path) == "" {
		return "", "", fmt.Errorf("仓库 %q 未配置有效本地路径", repoKey)
	}
	var baseCommit, branch string
	workDir := repoEntry.Path
	if !disableWorktree {
		baseSnap, snapErr := e.workspace(*run).Snapshot(ctx, repoEntry.Path)
		if snapErr != nil && run.RunnerID != "" {
			return "", "", snapErr
		}
		if run.WorkspaceMode == domain.WorkspaceModeNewWorktree && (snapErr != nil || !baseSnap.IsGitRepo) {
			return "", "", fmt.Errorf("仓库 %q 无法创建独立 Git Worktree", repoKey)
		}
		baseCommit, branch = baseSnap.HeadCommit, baseSnap.Branch
		if snapErr == nil && baseSnap.IsGitRepo {
			wtPath, wtBranch, wtErr := e.workspace(*run).EnsureWorktree(ctx, repoEntry.Path, run.ID, repoKey, baseCommit)
			if wtErr != nil {
				return "", "", fmt.Errorf("create isolated worktree for repo %q: %w", repoKey, wtErr)
			}
			workDir = wtPath
			branch = wtBranch
			if baseCommit == "" {
				if wtSnap, wtSnapErr := e.workspace(*run).Snapshot(ctx, wtPath); wtSnapErr == nil && wtSnap.IsGitRepo {
					baseCommit = wtSnap.HeadCommit
				}
			}
			e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
				"event":         "worktree_created",
				"repoKey":       repoKey,
				"workspacePath": wtPath,
				"branch":        wtBranch,
				"message":       fmt.Sprintf("已为仓库「%s」创建独立 Git Worktree：%s（分支 %s）", repoKey, wtPath, wtBranch),
			})
		}
	}

	if run.RepoWorkspaces == nil {
		run.RepoWorkspaces = make(map[string]domain.RepoWorkspace)
	}
	run.RepoWorkspaces[repoKey] = domain.RepoWorkspace{
		RepoKey:       repoKey,
		RepoPath:      repoEntry.Path,
		WorkspacePath: workDir,
		Branch:        branch,
		BaseCommit:    baseCommit,
	}
	if err := e.store.UpdateRun(ctx, *run); err != nil {
		return "", "", err
	}
	return workDir, baseCommit, nil
}

func (e *Engine) executeForEachPlanNodeLocked(
	ctx context.Context,
	proj domain.Project,
	task domain.Task,
	run domain.Run,
	act domain.NodeActivation,
	parent *domain.StagePlanNode,
	existingChildren []*domain.StagePlanNode,
	env map[string]any,
	defaultSOP domain.StageSOP,
	approvedPlan string,
	parentUpstream map[string]map[string]any,
	workDir string,
	baseCommit string,
	retry RunStageInput, targetKey string,
) (domain.NodeAttempt, error) {
	var items []any
	if len(parent.Spec.ForEach.Items) > 0 {
		items = parent.Spec.ForEach.Items
	} else if parent.Spec.ForEach.ItemsExpr != "" {
		val, evalErr := domain.EvalExpr(parent.Spec.ForEach.ItemsExpr, env)
		if evalErr != nil {
			now := time.Now().UTC()
			parent.Status = domain.PlanNodeStatusFailed
			parent.ErrorMessage = fmt.Sprintf("forEach.itemsExpr 执行失败: %v", evalErr)
			parent.FinishedAt = &now
			parent.UpdatedAt = now
			return domain.NodeAttempt{}, e.store.UpdateStagePlanNode(ctx, *parent)
		}
		items = toAnySliceForDAG(val)
	}

	maxItems := parent.Spec.ForEach.MaxItems
	if maxItems <= 0 || maxItems > 20 {
		maxItems = 20
	}
	if len(items) > maxItems {
		items = items[:maxItems]
	}

	now := time.Now().UTC()
	if len(items) == 0 {
		parent.Status = domain.PlanNodeStatusSkipped
		parent.OutputJSON = `{"results":[],"count":0}`
		parent.FinishedAt = &now
		parent.UpdatedAt = now
		return domain.NodeAttempt{}, e.store.UpdateStagePlanNode(ctx, *parent)
	}

	parent.Status = domain.PlanNodeStatusRunning
	if parent.StartedAt == nil {
		parent.StartedAt = &now
	}
	parent.UpdatedAt = now
	if err := e.store.UpdateStagePlanNode(ctx, *parent); err != nil {
		return domain.NodeAttempt{}, err
	}

	children := existingChildren
	if len(children) == 0 {
		itemIDToNodeKey := make(map[string]string, len(items))
		rawAfterByIdx := make(map[int][]string, len(items))
		for idx, item := range items {
			childKey := fmt.Sprintf("%s[%d]", parent.NodeKey, idx)
			if m, ok := item.(map[string]any); ok {
				if idStr, _ := m["id"].(string); strings.TrimSpace(idStr) != "" {
					itemIDToNodeKey[strings.TrimSpace(idStr)] = childKey
				}
				if rawAfter, ok := m["after"]; ok {
					for _, depRaw := range toAnySliceForDAG(rawAfter) {
						if depStr, ok := depRaw.(string); ok && strings.TrimSpace(depStr) != "" {
							rawAfterByIdx[idx] = append(rawAfterByIdx[idx], strings.TrimSpace(depStr))
						}
					}
				}
			}
		}

		for idx, item := range items {
			childKey := fmt.Sprintf("%s[%d]", parent.NodeKey, idx)
			itemKey := fmt.Sprintf("%d", idx)
			if m, ok := item.(map[string]any); ok {
				if idStr, _ := m["id"].(string); strings.TrimSpace(idStr) != "" {
					itemKey = strings.TrimSpace(idStr)
				} else if nameStr, _ := m["name"].(string); strings.TrimSpace(nameStr) != "" {
					itemKey = strings.TrimSpace(nameStr)
				} else if titleStr, _ := m["title"].(string); strings.TrimSpace(titleStr) != "" {
					itemKey = strings.TrimSpace(titleStr)
				}
			} else if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				itemKey = strings.TrimSpace(s)
			}

			childEnv := make(map[string]any, len(env)+2)
			for k, v := range env {
				childEnv[k] = v
			}
			childEnv["item"] = item
			childEnv["itemIndex"] = idx

			childSpec := parent.Spec
			childSpec.ID = childKey
			childSpec.ForEach = nil
			childSpec.Loop = nil
			childSpec.Needs = nil
			for _, depID := range rawAfterByIdx[idx] {
				if depNodeKey, ok := itemIDToNodeKey[depID]; ok {
					childSpec.Needs = append(childSpec.Needs, depNodeKey)
				}
			}
			if childSpec.Title != "" {
				renderedTitle := domain.RenderExprTemplate(parent.Spec.Title, childEnv)
				if renderedTitle == parent.Spec.Title {
					childSpec.Title = fmt.Sprintf("%s [%s]", parent.Spec.Title, itemKey)
				} else {
					childSpec.Title = renderedTitle
				}
			} else {
				childSpec.Title = fmt.Sprintf("%s [%s]", parent.NodeKey, itemKey)
			}
			childSpec.Objective = domain.RenderExprTemplate(parent.Spec.Objective, childEnv)

			payloadBytes, _ := json.Marshal(item)
			childNode := domain.StagePlanNode{
				ID:              uuid.NewString(),
				ActivationID:    act.ID,
				RunID:           run.ID,
				StageKey:        domain.StageImplement,
				NodeKey:         childKey,
				ParentNodeKey:   parent.NodeKey,
				ItemIndex:       idx,
				ItemKey:         itemKey,
				ItemPayloadJSON: string(payloadBytes),
				Spec:            childSpec,
				BatchIndex:      parent.BatchIndex,
				Status:          domain.PlanNodeStatusPending,
				CreatedAt:       now,
				UpdatedAt:       now,
			}
			if err := e.store.CreateStagePlanNode(ctx, childNode); err != nil {
				return domain.NodeAttempt{}, err
			}
			children = append(children, &childNode)
		}
	}

	childMap := make(map[string]*domain.StagePlanNode, len(children))
	for _, c := range children {
		childMap[c.NodeKey] = c
	}

	var lastAtt domain.NodeAttempt
	var blockingChildErr error

	for {
		if ctx.Err() != nil {
			blockingChildErr = ctx.Err()
			break
		}
		var nextChild *domain.StagePlanNode
		for _, c := range children {
			if retry.Action == StageActionRetryStep && c.NodeKey != targetKey {
				continue
			}
			if c.Status != domain.PlanNodeStatusPending {
				continue
			}
			depsOK := true
			for _, depKey := range c.Spec.Needs {
				dep, ok := childMap[depKey]
				if !ok || (dep.Status != domain.PlanNodeStatusSucceeded && dep.Status != domain.PlanNodeStatusSkipped) {
					depsOK = false
					break
				}
			}
			if depsOK {
				nextChild = c
				break
			}
		}
		if nextChild == nil {
			break
		}

		cNow := time.Now().UTC()
		nextChild.Status = domain.PlanNodeStatusRunning
		if nextChild.StartedAt == nil {
			nextChild.StartedAt = &cNow
		}
		nextChild.UpdatedAt = cNow
		if err := e.store.UpdateStagePlanNode(ctx, *nextChild); err != nil {
			return lastAtt, err
		}

		mergedUpstream := make(map[string]map[string]any, len(parentUpstream)+len(nextChild.Spec.Needs))
		for k, v := range parentUpstream {
			mergedUpstream[k] = v
		}
		for depKey, val := range collectUpstreamOutputs(nextChild.Spec.Needs, childMap) {
			mergedUpstream[depKey] = val
		}

		childInput := RunStageInput{Action: StageActionStart}
		if nextChild.NodeKey == targetKey {
			childInput = retry
		}
		stageRes, execErr := e.executeSubSOPPlanNode(ctx, proj, task, run, act, *nextChild, defaultSOP, approvedPlan, mergedUpstream, workDir, baseCommit, childInput)
		if stageRes.FinalAttempt.ID != "" {
			lastAtt = stageRes.FinalAttempt
		}
		cDone := time.Now().UTC()
		outMap := buildPlanNodeOutputMap(stageRes, execErr)
		if ob, mErr := json.Marshal(outMap); mErr == nil {
			nextChild.OutputJSON = string(ob)
		}
		nextChild.UpdatedAt = cDone
		cwCtx, cwCancel := boundedWriteCtx(ctx)
		if childInput.Action == StageActionRetryStep && execErr == nil && stageRes.Outcome == StageOutcomeBlocked && stageRes.FinalAttempt.Status == domain.NodeStatusSucceeded {
			nextChild.Status = domain.PlanNodeStatusPending
			if err := e.store.UpdateStagePlanNode(cwCtx, *nextChild); err != nil {
				cwCancel()
				return lastAtt, err
			}
			cwCancel()
			break
		}
		if execErr == nil && stageRes.Outcome == StageOutcomeNeedsHuman {
			nextChild.Status = domain.PlanNodeStatusWaitingHuman
			nextChild.ErrorMessage = stageRes.ErrorMessage
			if nextChild.ErrorMessage == "" {
				nextChild.ErrorMessage = "子工作包等待人工仲裁"
			}
			if err := e.store.UpdateStagePlanNode(cwCtx, *nextChild); err != nil {
				cwCancel()
				return lastAtt, err
			}
			cwCancel()
			continue
		}
		nextChild.PassCount++
		nextChild.FinishedAt = &cDone
		if execErr != nil || stageRes.Outcome != StageOutcomeCompleted {
			nextChild.Status = domain.PlanNodeStatusFailed
			nextChild.ErrorMessage = stageRes.ErrorMessage
			if nextChild.ErrorMessage == "" && execErr != nil {
				nextChild.ErrorMessage = execErr.Error()
			}
			if err := e.store.UpdateStagePlanNode(cwCtx, *nextChild); err != nil {
				cwCancel()
				return lastAtt, err
			}
			cwCancel()
			if execErr != nil {
				blockingChildErr = execErr
				break
			}
		} else {
			nextChild.Status = domain.PlanNodeStatusSucceeded
			nextChild.ErrorMessage = ""
			if err := e.store.UpdateStagePlanNode(cwCtx, *nextChild); err != nil {
				cwCancel()
				return lastAtt, err
			}
			cwCancel()
		}
	}

	sort.Slice(children, func(i, j int) bool { return children[i].ItemIndex < children[j].ItemIndex })
	results := make([]any, 0, len(children))
	anyPending := false
	anyFailed := false
	anyWaiting := false
	var firstFailMsg, firstWaitMsg string
	for _, c := range children {
		if c.Status == domain.PlanNodeStatusWaitingHuman {
			anyWaiting = true
			if firstWaitMsg == "" && c.ErrorMessage != "" {
				firstWaitMsg = c.ErrorMessage
			}
		} else if c.Status == domain.PlanNodeStatusPending {
			anyPending = true
		} else if c.Status == domain.PlanNodeStatusFailed || c.Status == domain.PlanNodeStatusRunning {
			anyFailed = true
			if firstFailMsg == "" && c.ErrorMessage != "" {
				firstFailMsg = c.ErrorMessage
			}
		}
		resItem := parseJSONObject(c.OutputJSON)
		if resItem == nil {
			resItem = map[string]any{}
		}
		resItem["itemIndex"] = c.ItemIndex
		if c.ItemKey != "" {
			resItem["itemKey"] = c.ItemKey
		}
		resItem["status"] = string(c.Status)
		results = append(results, resItem)
	}

	pDone := time.Now().UTC()
	parentOut, _ := json.Marshal(map[string]any{
		"results": results,
		"count":   len(results),
	})
	parent.OutputJSON = string(parentOut)
	parent.UpdatedAt = pDone
	if blockingChildErr == nil && !anyFailed && anyWaiting {
		parent.Status = domain.PlanNodeStatusWaitingHuman
		if firstWaitMsg != "" {
			parent.ErrorMessage = firstWaitMsg
		} else {
			parent.ErrorMessage = "forEach 子工作包等待人工仲裁"
		}
	} else if anyPending && !anyFailed && blockingChildErr == nil && retry.Action == StageActionRetryStep {
		parent.Status = domain.PlanNodeStatusPending
	} else {
		parent.PassCount++
		parent.FinishedAt = &pDone
		if blockingChildErr != nil || anyFailed || anyPending {
			parent.Status = domain.PlanNodeStatusFailed
			if firstFailMsg != "" {
				parent.ErrorMessage = firstFailMsg
			} else if blockingChildErr != nil {
				parent.ErrorMessage = blockingChildErr.Error()
			} else {
				parent.ErrorMessage = "forEach 子工作包存在失败项"
			}
		} else {
			parent.Status = domain.PlanNodeStatusSucceeded
			parent.ErrorMessage = ""
		}
	}
	pwCtx, pwCancel := boundedWriteCtx(ctx)
	defer pwCancel()
	if err := e.store.UpdateStagePlanNode(pwCtx, *parent); err != nil {
		return lastAtt, err
	}
	if parent.Spec.ContinueOnFailure && ctx.Err() == nil {
		return lastAtt, nil
	}
	return lastAtt, blockingChildErr
}

func frozenFinalGateNode(act domain.NodeActivation, fgSOP domain.StageSOP, planNodes []domain.StagePlanNode, now time.Time) domain.StagePlanNode {
	maxBatch := 0
	for _, pn := range planNodes {
		if pn.BatchIndex > maxBatch && pn.NodeKey != domain.SOPKeyFinalGate {
			maxBatch = pn.BatchIndex
		}
	}

	fgPN := domain.StagePlanNode{
		ID:           uuid.NewString(),
		ActivationID: act.ID,
		RunID:        act.RunID,
		StageKey:     domain.StageImplement,
		NodeKey:      domain.SOPKeyFinalGate,
		Spec: domain.PlanNodeSpec{
			ID:        domain.SOPKeyFinalGate,
			Title:     fgSOP.Name,
			Kind:      domain.PlanNodeKindSubSOP,
			SOPKey:    domain.SOPKeyFinalGate,
			RepoKey:   fgSOP.TargetRepo,
			Objective: "执行项目级最终门禁检查与集成审查",
		},
		BatchIndex: maxBatch + 1,
		Status:     domain.PlanNodeStatusPending,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if fgPN.Spec.Title == "" {
		fgPN.Spec.Title = "项目最终门禁"
	}
	return fgPN
}

func (e *Engine) executeFinalGateNodeLocked(
	ctx context.Context,
	proj domain.Project,
	task domain.Task,
	run *domain.Run,
	act domain.NodeActivation,
	fgSOP domain.StageSOP,
	approvedPlan string,
	planNodes []domain.StagePlanNode,
	disableWorktree bool,
	usedRepos map[string]bool,
	action StageActionKind,
	targetStepKey string,
	promptOverride string,
	modelAlias string,
	modelOverride *domain.ModelSpec,
	holdWorkspaceUntilReceipt func(func()),
) (domain.NodeAttempt, error) {
	if action == "" {
		action = StageActionStart
	}
	now := time.Now().UTC()
	fgPN, err := e.store.GetStagePlanNodeByKey(ctx, act.ID, domain.SOPKeyFinalGate)
	if errors.Is(err, repo.ErrNotFound) {
		fgPN = frozenFinalGateNode(act, fgSOP, planNodes, now)
		err = e.store.CreateStagePlanNode(ctx, fgPN)
	}
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	if fgPN.Status == domain.PlanNodeStatusSucceeded && action == StageActionStart {
		return domain.NodeAttempt{}, nil
	}

	// The generated final gate follows this round's frozen project template.
	fgPN.Spec.RepoKey = fgSOP.TargetRepo
	if fgSOP.Name != "" {
		fgPN.Spec.Title = fgSOP.Name
	}
	effRepo := effectivePlanNodeRepoKey(proj, act, fgPN.Spec)
	workDir, baseCommit, wsErr := e.resolvePlanNodeWorkspaceLocked(ctx, proj, run, effRepo, disableWorktree)
	if wsErr != nil {
		fgPN.Status = domain.PlanNodeStatusFailed
		fgPN.ErrorMessage = wsErr.Error()
		fgPN.UpdatedAt = now
		return domain.NodeAttempt{}, errors.Join(wsErr, e.store.UpdateStagePlanNode(ctx, fgPN))
	}
	if disableWorktree {
		release, waited, err := e.acquireSharedWorkspace(ctx, *run, task, workDir, effRepo, fgPN.NodeKey)
		if err != nil {
			return domain.NodeAttempt{}, err
		}
		holdWorkspaceUntilReceipt(release)
		base, branch, err := e.reanchorSharedWorkspaceLocked(ctx, *run, workDir, effRepo, fgPN.NodeKey, baseCommit, waited || !usedRepos[effRepo])
		if err != nil {
			return domain.NodeAttempt{}, err
		}
		if err := e.saveWorkspaceAnchor(ctx, run, workDir, effRepo, base, branch); err != nil {
			return domain.NodeAttempt{}, err
		}
		baseCommit = base
	}

	fgPN.Status = domain.PlanNodeStatusRunning
	if fgPN.StartedAt == nil {
		fgPN.StartedAt = &now
	}
	fgPN.ErrorMessage = ""
	fgPN.UpdatedAt = now
	if err := e.store.UpdateStagePlanNode(ctx, fgPN); err != nil {
		return domain.NodeAttempt{}, err
	}

	e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
		"event":    "final_gate_started",
		"stageKey": domain.StageImplement,
		"nodeKey":  domain.SOPKeyFinalGate,
		"message":  fmt.Sprintf("所有工作包已完成，开始执行项目最终门禁「%s」…", fgPN.Spec.Title),
	})

	stageRes, execErr := e.executeSubSOPPlanNode(ctx, proj, task, *run, act, fgPN, fgSOP, approvedPlan, nil, workDir, baseCommit, RunStageInput{Action: action, TargetStepKey: targetStepKey, PromptOverride: promptOverride, ModelAlias: modelAlias, ModelOverride: modelOverride})
	done := time.Now().UTC()
	singleGatePartial := action == StageActionRetryStep &&
		execErr == nil &&
		stageRes.Outcome == StageOutcomeBlocked &&
		!stageRes.AllStepsSatisfied &&
		stageRes.FinalAttempt.Status == domain.NodeStatusSucceeded
	if !singleGatePartial {
		fgPN.PassCount++
	}
	fgPN.FinishedAt = &done
	fgPN.UpdatedAt = done
	if ob, mErr := json.Marshal(buildPlanNodeOutputMap(stageRes, execErr)); mErr == nil {
		fgPN.OutputJSON = string(ob)
	}
	if singleGatePartial {
		fgPN.Status = domain.PlanNodeStatusPending
		fgPN.ErrorMessage = stageRes.ErrorMessage
		if fgPN.ErrorMessage == "" {
			fgPN.ErrorMessage = "单步已完成，最终门禁内仍有后续步骤待执行"
		}
		wCtx, wCancel := boundedWriteCtx(ctx)
		defer wCancel()
		return stageRes.FinalAttempt, e.store.UpdateStagePlanNode(wCtx, fgPN)
	}
	if execErr == nil && stageRes.Outcome == StageOutcomeNeedsHuman {
		fgPN.Status = domain.PlanNodeStatusWaitingHuman
		fgPN.ErrorMessage = stageRes.ErrorMessage
		if fgPN.ErrorMessage == "" {
			fgPN.ErrorMessage = "项目最终门禁等待人工仲裁"
		}
	} else if execErr != nil || stageRes.Outcome != StageOutcomeCompleted {
		fgPN.Status = domain.PlanNodeStatusFailed
		fgPN.ErrorMessage = stageRes.ErrorMessage
		if fgPN.ErrorMessage == "" && execErr != nil {
			fgPN.ErrorMessage = execErr.Error()
		}
	} else {
		fgPN.Status = domain.PlanNodeStatusSucceeded
		fgPN.ErrorMessage = ""
	}
	wCtx, wCancel := boundedWriteCtx(ctx)
	defer wCancel()
	return stageRes.FinalAttempt, errors.Join(execErr, e.store.UpdateStagePlanNode(wCtx, fgPN))
}

func verifyRequiredPlanNodes(ctx context.Context, store repo.Store, act domain.NodeActivation) error {
	if act.ExecutionPlan == nil {
		return nil
	}
	nodes, err := store.ListStagePlanNodes(ctx, act.ID)
	if err != nil {
		return err
	}
	found := make(map[string]bool, len(nodes))
	for _, pn := range nodes {
		found[pn.NodeKey] = true
		if pn.Spec.ContinueOnFailure {
			continue
		}
		switch pn.Status {
		case domain.PlanNodeStatusSucceeded, "waived":
			continue
		case domain.PlanNodeStatusSkipped:
			if pn.Spec.When != "" && pn.OutputJSON == "" {
				when, err := domain.EvalBoolExpr(pn.Spec.When, buildPlanEnv(nodes, pn.PassCount+1))
				if err == nil && !when {
					continue
				}
			}
		}
		return fmt.Errorf("工作包 %s 尚未通过交付验证（%s）", pn.NodeKey, pn.Status)
	}
	for _, spec := range act.ExecutionPlan.Nodes {
		if !spec.ContinueOnFailure && !found[spec.ID] {
			return fmt.Errorf("缺少工作包 %s 的执行记录", spec.ID)
		}
	}
	if len(act.SubSOPSnapshots[domain.SOPKeyFinalGate].Steps) > 0 && !found[domain.SOPKeyFinalGate] {
		return fmt.Errorf("缺少项目最终门禁执行记录")
	}
	return nil
}

func (e *Engine) finalizeImplementDAGReceiptLocked(
	ctx context.Context,
	proj domain.Project,
	task domain.Task,
	run domain.Run,
	act domain.NodeActivation,
	lastAttempt domain.NodeAttempt,
) (domain.NodeAttempt, error) {
	allAttempts, err := e.store.ListNodeAttempts(ctx, run.ID)
	if err != nil {
		return lastAttempt, err
	}
	planNodes, err := e.store.ListStagePlanNodes(ctx, act.ID)
	if err != nil {
		return lastAttempt, err
	}
	pnByID := make(map[string]domain.StagePlanNode, len(planNodes))
	for _, pn := range planNodes {
		pnByID[pn.ID] = pn
	}
	defaultSOP := e.effectiveActivationSOP(ctx, run, domain.StageImplement, &act)

	repoReports := make(map[string]*domain.CheckerReport)
	var (
		implSummaries    []string
		reviewSummaries  []string
		versions         []string
		entries          []string
		foundUntouched   []string
		manualConfirm    []string
		securityChecks   []domain.SecurityRedlineCheck
		waivedReviews    []domain.WaivedReviewRecord
		lastFreshAttempt = lastAttempt
	)
	seenUntouched := make(map[string]bool)
	seenManual := make(map[string]bool)

	// Select ONLY the latest fresh attempt per (PlanNodeID, EffectiveStepKey) BEFORE aggregating
	// summaries, AC coverage, or waivers so superseded rework attempts never bleed into the receipt.
	latestFreshByStep := make(map[string]domain.NodeAttempt)
	var latestFreshOrder []string
	reused := make(map[string]string)
	for _, pn := range planNodes {
		if pn.Status == domain.PlanNodeStatusSucceeded && pn.SourcePlanNodeID != "" {
			reused[pn.SourcePlanNodeID] = pn.ID
		}
	}
	hasCurrent := make(map[string]bool)
	for _, a := range allAttempts {
		if a.ActivationID == act.ID && !a.Stale {
			hasCurrent[a.PlanNodeID] = true
		}
	}
	for _, a := range allAttempts {
		if a.Stale {
			continue
		}
		if a.ActivationID != act.ID {
			currentID := reused[a.PlanNodeID]
			if currentID == "" || hasCurrent[currentID] || a.AgreementVersion != task.AgreementVersion {
				continue
			}
			a.PlanNodeID = currentID
		}
		skKey := a.PlanNodeID + ":" + a.EffectiveStepKey()
		prev, exists := latestFreshByStep[skKey]
		if !exists {
			latestFreshOrder = append(latestFreshOrder, skKey)
			latestFreshByStep[skKey] = a
		} else if a.AttemptNumber > prev.AttemptNumber || (a.AttemptNumber == prev.AttemptNumber && !a.StartedAt.Before(prev.StartedAt)) {
			latestFreshByStep[skKey] = a
		}
	}

	resolveAttemptWorkDir := func(a domain.NodeAttempt) string {
		if pn := pnByID[a.PlanNodeID]; pn.ID != "" {
			key := effectivePlanNodeRepoKey(proj, act, pn.Spec)
			if rw, ok := run.RepoWorkspaces[key]; ok {
				return rw.WorkspacePath
			}
			if key != "" {
				if len(proj.Repos) > 1 {
					entry, exists := proj.FindRepo(key)
					if !exists || entry.Path != run.WorkspacePath {
						return ""
					}
				} else if len(run.RepoWorkspaces) > 0 {
					return ""
				}
			}
		}
		return run.WorkspacePath
	}

	for _, skKey := range latestFreshOrder {
		a := latestFreshByStep[skKey]
		if a.ActivationID == act.ID {
			lastFreshAttempt = a
		}
		repoKey := effectivePlanNodeRepoKey(proj, act, pnByID[a.PlanNodeID].Spec)
		if _, exists := repoReports[repoKey]; !exists {
			repoReports[repoKey] = nil
		}
		if a.StepKind == domain.StepKindCheck && a.ArtifactsJSON != "" {
			var parsed struct {
				CheckerReport *domain.CheckerReport `json:"checkerReport"`
			}
			if json.Unmarshal([]byte(a.ArtifactsJSON), &parsed) == nil && parsed.CheckerReport != nil {
				if _, bound := run.RepoWorkspaces[repoKey]; bound {
					for i := range parsed.CheckerReport.CommitChecks {
						parsed.CheckerReport.CommitChecks[i].RepoKey = repoKey
					}
				}
				if parsed.CheckerReport.Passed || !pnByID[a.PlanNodeID].Spec.ContinueOnFailure {
					repoReports[repoKey] = mergeCheckerReports(repoReports[repoKey], *parsed.CheckerReport)
				} else {
					manualConfirm = append(manualConfirm, fmt.Sprintf("可继续执行的工作包 %s 检查失败", pnByID[a.PlanNodeID].NodeKey))
				}
			}
		}
		if a.GatePayloadJSON != "" {
			var p struct {
				Summary            string                        `json:"summary"`
				ReviewSummary      string                        `json:"review_summary"`
				VerifiableVersion  string                        `json:"verifiable_version"`
				ExperienceEntry    string                        `json:"experience_entry"`
				SecurityChecks     []domain.SecurityRedlineCheck `json:"security_checks"`
				FoundButUntouched  []string                      `json:"found_but_untouched"`
				ManualConfirmItems []string                      `json:"manual_confirm_items"`
			}
			if json.Unmarshal([]byte(a.GatePayloadJSON), &p) == nil {
				if s := strings.TrimSpace(p.Summary); s != "" {
					implSummaries = append(implSummaries, s)
				}
				if rs := strings.TrimSpace(p.ReviewSummary); rs != "" {
					reviewSummaries = append(reviewSummaries, rs)
				}
				if strings.TrimSpace(p.VerifiableVersion) != "" {
					versions = append(versions, strings.TrimSpace(p.VerifiableVersion))
				}
				if strings.TrimSpace(p.ExperienceEntry) != "" {
					entries = append(entries, strings.TrimSpace(p.ExperienceEntry))
				}
				for _, u := range p.FoundButUntouched {
					if u = strings.TrimSpace(u); u != "" && !seenUntouched[u] {
						seenUntouched[u] = true
						foundUntouched = append(foundUntouched, u)
					}
				}
				for _, m := range p.ManualConfirmItems {
					if m = strings.TrimSpace(m); m != "" && !seenManual[m] {
						seenManual[m] = true
						manualConfirm = append(manualConfirm, m)
					}
				}
				if len(p.SecurityChecks) > 0 {
					securityChecks = append(securityChecks, p.SecurityChecks...)
				}
			}
		}
		if a.StepKind == domain.StepKindReview && a.GateVerdict == "waived" {
			pn := pnByID[a.PlanNodeID]
			stepName := a.EffectiveStepKey()
			if pn.ID != "" {
				pnSOP := resolvePlanNodeSOP(act, pn, defaultSOP)
				if st, ok := pnSOP.StepByKey(a.EffectiveStepKey()); ok && strings.TrimSpace(st.Name) != "" {
					stepName = st.Name
				}
			}
			if wRec, ok := parseWaivedReviewRecord(a, pn.NodeKey, pn.Spec.Title, stepName); ok {
				waivedReviews = append(waivedReviews, wRec)
			}
		}
	}

	verifiedAttempts := make([]domain.NodeAttempt, 0, len(latestFreshOrder))
	for _, key := range latestFreshOrder {
		verifiedAttempts = append(verifiedAttempts, latestFreshByStep[key])
	}
	if len(repoReports) == 0 {
		repoReports[proj.PrimaryRepoName()] = nil
	}
	for key, report := range repoReports {
		if report == nil {
			workspace := run
			if rw, ok := run.RepoWorkspaces[key]; ok {
				workspace.WorkspacePath, workspace.BaseCommit = rw.WorkspacePath, rw.BaseCommit
			}
			workspace.RepoWorkspaces = nil
			rep := e.collectWorkspaceSnapshotReport(ctx, workspace, proj)
			repoReports[key] = &rep
		}
	}
	mergedReport := mergeRepoCheckerReports(repoReports)

	aggAC := aggregateDAGACCoverage(verifiedAttempts, task, proj, act, pnByID, defaultSOP)

	mergedSummary := strings.Join(implSummaries, "；")
	expEntry, additionalEntries := receiptExperienceEntries(entries)
	if len(additionalEntries) > 0 {
		if len(reviewSummaries) == 0 && mergedSummary != "" {
			reviewSummaries = append(reviewSummaries, mergedSummary)
		}
		reviewSummaries = append(reviewSummaries, "其他体验入口与说明："+strings.Join(additionalEntries, "；"))
	}
	mergedReview := strings.Join(reviewSummaries, "；")
	aggPayload, _ := json.Marshal(map[string]any{
		"verdict":              "pass",
		"summary":              mergedSummary,
		"review_summary":       mergedReview,
		"verifiable_version":   strings.Join(distinctValues(versions), "；"),
		"experience_entry":     expEntry,
		"ac_coverage":          aggAC,
		"security_checks":      securityChecks,
		"found_but_untouched":  foundUntouched,
		"manual_confirm_items": manualConfirm,
		"waived_reviews":       waivedReviews,
	})

	verifiedSnapshots, err := e.verifyReceiptSnapshots(ctx, proj, task, run, act, planNodes, verifiedAttempts, resolveAttemptWorkDir)
	if err != nil {
		return lastFreshAttempt, err
	}
	finished := time.Now().UTC()
	run.CurrentHeadCommit = verifiedSnapshots.HeadCommit
	for key, token := range verifiedSnapshots.RepoSnapshots {
		if rw, ok := run.RepoWorkspaces[key]; ok {
			rw.HeadCommit = token
			run.RepoWorkspaces[key] = rw
		}
	}
	act.Status, act.UpdatedAt = domain.NodeStatusSucceeded, finished
	if err := e.store.UpdateNodeActivation(ctx, act); err != nil {
		return lastFreshAttempt, err
	}
	anchor := lastFreshAttempt
	anchor.GatePayloadJSON = string(aggPayload)
	if len(run.RepoWorkspaces) > 0 && run.CurrentHeadCommit != "" {
		anchor.HeadCommit = run.CurrentHeadCommit
	} else if anchor.HeadCommit == "" && mergedReport != nil && mergedReport.HeadCommit != "" {
		anchor.HeadCommit = mergedReport.HeadCommit
	}
	if pubErr := e.publishStrictDeliveryReceipt(ctx, proj, task, run, anchor, mergedReport, verifiedSnapshots); pubErr != nil {
		e.failAttemptAndRun(ctx, lastFreshAttempt, "发布交付回执失败："+pubErr.Error())
		return lastFreshAttempt, pubErr
	}
	if lastFreshAttempt.ID == "" {
		return anchor, nil
	}
	return lastFreshAttempt, nil
}

// aggregateDAGACCoverage first follows step progression within each package, then
// combines independent package conclusions with failed/stale/pending precedence.
func aggregateDAGACCoverage(attempts []domain.NodeAttempt, task domain.Task, proj domain.Project, act domain.NodeActivation, planNodes map[string]domain.StagePlanNode, defaultSOP domain.StageSOP) []domain.ACVerificationItem {
	stepOrder := func(a domain.NodeAttempt) int {
		sop := resolvePlanNodeSOP(act, planNodes[a.PlanNodeID], defaultSOP)
		for i, step := range sop.Steps {
			if step.Key == a.EffectiveStepKey() {
				return i
			}
		}
		return -1
	}
	sort.SliceStable(attempts, func(i, j int) bool {
		a, b := attempts[i], attempts[j]
		if !a.StartedAt.Equal(b.StartedAt) {
			return a.StartedAt.Before(b.StartedAt)
		}
		if stepOrder(a) != stepOrder(b) {
			return stepOrder(a) < stepOrder(b)
		}
		return a.AttemptNumber < b.AttemptNumber
	})
	byPackage := make(map[string]map[string]domain.ACVerificationItem)
	for _, a := range attempts {
		if a.Stale {
			continue
		}
		var payload struct {
			ACCoverage []domain.ACVerificationItem `json:"ac_coverage"`
		}
		if json.Unmarshal([]byte(a.GatePayloadJSON), &payload) != nil {
			continue
		}
		if byPackage[a.PlanNodeID] == nil {
			byPackage[a.PlanNodeID] = make(map[string]domain.ACVerificationItem)
		}
		for _, item := range payload.ACCoverage {
			if item.ACID != "" {
				byPackage[a.PlanNodeID][item.ACID] = item
			}
		}
	}
	packageIDs := make([]string, 0, len(byPackage))
	for id := range byPackage {
		packageIDs = append(packageIDs, id)
	}
	sort.Strings(packageIDs)
	merged := make(map[string]domain.ACVerificationItem)
	for _, id := range packageIDs {
		pn := planNodes[id]
		for acID, item := range byPackage[id] {
			result := domain.ACPackageVerification{PlanNodeKey: pn.NodeKey, PlanNodeTitle: pn.Spec.Title, RepoKey: effectivePlanNodeRepoKey(proj, act, pn.Spec), Status: item.Status, Evidence: item.Evidence}
			combined, exists := merged[acID]
			if !exists {
				combined = item
				combined.PackageResults = nil
			}
			combined.PackageResults = append(combined.PackageResults, result)
			if acStatusRank(item.Status) > acStatusRank(combined.Status) {
				combined.Status = item.Status
			}
			merged[acID] = combined
		}
	}
	for id, item := range merged {
		if len(item.PackageResults) > 1 {
			var evidence []string
			for _, result := range item.PackageResults {
				label := result.PlanNodeTitle
				if label == "" {
					label = result.PlanNodeKey
				}
				if result.RepoKey != "" {
					label += " / " + result.RepoKey
				}
				evidence = append(evidence, fmt.Sprintf("[%s] %s：%s", label, result.Status, result.Evidence))
			}
			item.Evidence = strings.Join(evidence, "\n")
		}
		if item.Status != domain.ACStatusVerified {
			item.VerifiedInVersion = 0
		}
		merged[id] = item
	}
	var out []domain.ACVerificationItem
	for _, ac := range task.Agreement.ACs {
		if item, ok := merged[ac.ID]; ok {
			out = append(out, item)
			delete(merged, ac.ID)
		}
	}
	remaining := make([]string, 0, len(merged))
	for id := range merged {
		remaining = append(remaining, id)
	}
	sort.Strings(remaining)
	for _, id := range remaining {
		out = append(out, merged[id])
	}
	return out
}

func acStatusRank(st domain.ACVerificationStatus) int {
	switch st {
	case domain.ACStatusFailed:
		return 4
	case domain.ACStatusStale:
		return 3
	case domain.ACStatusPendingVerification:
		return 2
	case domain.ACStatusVerified:
		return 1
	default:
		return 2
	}
}

// mergeRepoCheckerReports qualifies paths before combining results so identical
// relative paths and findings in different repositories remain distinct.
func mergeRepoCheckerReports(reports map[string]*domain.CheckerReport) *domain.CheckerReport {
	var merged *domain.CheckerReport
	files := make(map[string][]string)
	for _, key := range slices.Sorted(maps.Keys(reports)) {
		report := *reports[key]
		if key != "" && len(report.ChangedFiles) > 0 {
			files[key] = distinctValues(report.ChangedFiles)
		}
		if len(reports) > 1 {
			report.ChangedFiles = slices.Clone(report.ChangedFiles)
			for i, path := range report.ChangedFiles {
				report.ChangedFiles[i] = key + ":" + path
			}
			report.DiffFindings = slices.Clone(report.DiffFindings)
			for i := range report.DiffFindings {
				if report.DiffFindings[i].File != "" {
					report.DiffFindings[i].File = key + ":" + report.DiffFindings[i].File
				}
			}
			// A commit range only describes one Git repository.
			report.HeadCommit, report.BaseCommit = "", ""
		}
		merged = mergeCheckerReports(merged, report)
	}
	if merged != nil && len(files) > 0 {
		merged.RepoChangedFiles = files
	}
	return merged
}

func receiptExperienceEntries(entries []string) (string, []string) {
	entries = distinctValues(entries)
	if len(entries) == 0 {
		return "", nil
	}
	for i, entry := range entries {
		u, err := url.ParseRequestURI(entry)
		if err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && !strings.ContainsAny(entry, " \t\r\n") {
			return entry, slices.Delete(entries, i, i+1)
		}
	}
	return entries[0], entries[1:]
}

func isPlanNodeReadyLocked(
	pn *domain.StagePlanNode,
	topByKey map[string]*domain.StagePlanNode,
	implicitLoopWaits map[string][]string,
) bool {
	for _, depKey := range pn.Spec.Needs {
		dep, ok := topByKey[depKey]
		if !ok {
			return false
		}
		if dep.Status == domain.PlanNodeStatusSucceeded || dep.Status == domain.PlanNodeStatusSkipped {
			continue
		}
		if dep.Status == domain.PlanNodeStatusFailed && dep.Spec.ContinueOnFailure {
			continue
		}
		return false
	}
	for _, loopKey := range implicitLoopWaits[pn.NodeKey] {
		ln, ok := topByKey[loopKey]
		if !ok {
			return false
		}
		if ln.Status != domain.PlanNodeStatusSucceeded && ln.Status != domain.PlanNodeStatusSkipped {
			return false
		}
	}
	return true
}

func computeImplicitLoopWaits(nodes []domain.PlanNodeSpec) map[string][]string {
	out := make(map[string][]string)
	var loops []domain.PlanNodeSpec
	for _, n := range nodes {
		if n.Loop != nil {
			loops = append(loops, n)
		}
	}
	if len(loops) == 0 {
		return out
	}
	for _, lp := range loops {
		rangeSet := computeLoopRangeInRuntime(nodes, lp.Loop.BackTo, lp.ID)
		for _, candidate := range nodes {
			if rangeSet[candidate.ID] || candidate.ID == lp.ID {
				continue
			}
			for _, dep := range candidate.Needs {
				if rangeSet[dep] && dep != lp.ID {
					out[candidate.ID] = append(out[candidate.ID], lp.ID)
					break
				}
			}
		}
	}
	return out
}

func computeLoopRangeInRuntime(nodes []domain.PlanNodeSpec, backTo, loopNode string) map[string]bool {
	needsMap := make(map[string][]string, len(nodes))
	for _, n := range nodes {
		needsMap[n.ID] = n.Needs
	}
	upstream := make(map[string]map[string]bool, len(nodes))
	var visit func(id string) map[string]bool
	visit = func(id string) map[string]bool {
		if m, ok := upstream[id]; ok {
			return m
		}
		anc := make(map[string]bool)
		upstream[id] = anc
		for _, d := range needsMap[id] {
			anc[d] = true
			for k := range visit(d) {
				anc[k] = true
			}
		}
		return anc
	}
	for _, n := range nodes {
		visit(n.ID)
	}
	out := map[string]bool{backTo: true, loopNode: true}
	for _, n := range nodes {
		fromBackTo := n.ID == backTo || upstream[n.ID][backTo]
		beforeLoop := n.ID == loopNode || upstream[loopNode][n.ID]
		if fromBackTo && beforeLoop {
			out[n.ID] = true
		}
	}
	return out
}

func buildPlanEnv(nodes []domain.StagePlanNode, currentPass int) map[string]any {
	nodesMap := make(map[string]any, len(nodes))
	for _, pn := range nodes {
		if pn.ParentNodeKey != "" {
			continue
		}
		outObj := parseJSONObject(pn.OutputJSON)
		entry := map[string]any{
			"status": string(pn.Status),
			"output": outObj,
			"signal": parseJSONObject(pn.HumanSignalJSON),
			"pass":   pn.PassCount,
			"error":  nilIfEmpty(pn.ErrorMessage),
		}
		if resSlice, ok := outObj["results"]; ok {
			entry["results"] = resSlice
		}
		nodesMap[pn.NodeKey] = entry
	}
	return map[string]any{
		"nodes": nodesMap,
		"pass":  currentPass,
	}
}

func collectUpstreamOutputs(needs []string, byKey map[string]*domain.StagePlanNode) map[string]map[string]any {
	if len(needs) == 0 {
		return nil
	}
	out := make(map[string]map[string]any)
	visited := make(map[string]bool)
	var collect func(keys []string)
	collect = func(keys []string) {
		for _, k := range keys {
			if visited[k] {
				continue
			}
			visited[k] = true
			pn, ok := byKey[k]
			if !ok {
				continue
			}
			if pn.OutputJSON != "" {
				if obj := parseJSONObject(pn.OutputJSON); len(obj) > 0 {
					out[k] = obj
				}
			}
			// Checkpoint gates pass through their direct predecessors' outputs to downstream work packages.
			if pn.Spec.EffectiveKind() == domain.PlanNodeKindCheckpoint && len(pn.Spec.Needs) > 0 {
				collect(pn.Spec.Needs)
			}
		}
	}
	collect(needs)
	if len(out) == 0 {
		return nil
	}
	return out
}

func buildPlanNodeOutputMap(res StageResult, execErr error) map[string]any {
	out := make(map[string]any)
	if len(res.GatePayloadJSON) > 0 {
		_ = json.Unmarshal(res.GatePayloadJSON, &out)
	}
	if res.FinalAttempt.GatePayloadJSON != "" {
		var finalMap map[string]any
		if json.Unmarshal([]byte(res.FinalAttempt.GatePayloadJSON), &finalMap) == nil {
			for k, v := range finalMap {
				out[k] = v
			}
		}
	}
	passed := execErr == nil && res.Outcome == StageOutcomeCompleted
	if _, ok := out["passed"]; !ok {
		out["passed"] = passed
	}
	if res.LatestCheckerReport != nil {
		out["checkerPassed"] = res.LatestCheckerReport.Passed
		if summary, ok := out["summary"].(string); !ok || summary == "" {
			out["summary"] = summarizeCheckerOneLine(*res.LatestCheckerReport)
		}
	}
	if passed {
		out["status"] = string(domain.PlanNodeStatusSucceeded)
		if _, ok := out["verdict"]; !ok {
			out["verdict"] = "pass"
		}
	} else if execErr == nil && res.Outcome == StageOutcomeNeedsHuman {
		out["status"] = string(domain.PlanNodeStatusWaitingHuman)
		if res.ErrorMessage != "" {
			out["error"] = res.ErrorMessage
		}
		if _, ok := out["verdict"]; !ok {
			if strings.TrimSpace(res.FinalAttempt.GateVerdict) != "" {
				out["verdict"] = res.FinalAttempt.GateVerdict
			} else {
				out["verdict"] = "need_human"
			}
		}
	} else {
		out["status"] = string(domain.PlanNodeStatusFailed)
		if res.ErrorMessage != "" {
			out["error"] = res.ErrorMessage
		} else if execErr != nil {
			out["error"] = execErr.Error()
		}
		if _, ok := out["verdict"]; !ok {
			out["verdict"] = "fail"
		}
	}
	return out
}

func parseJSONObject(raw string) map[string]any {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var m map[string]any
	if json.Unmarshal([]byte(raw), &m) == nil {
		return m
	}
	return nil
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func toAnySliceForDAG(v any) []any {
	if v == nil {
		return nil
	}
	if arr, ok := v.([]any); ok {
		return arr
	}
	if arr, ok := v.([]string); ok {
		out := make([]any, len(arr))
		for i, s := range arr {
			out[i] = s
		}
		return out
	}
	return nil
}
