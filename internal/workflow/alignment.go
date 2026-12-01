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
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

// ErrStageConflict is returned when a reply/confirm targets a stale or superseded draft attempt.
var ErrStageConflict = errors.New("当前草案已有更新版本，请刷新后再操作")

// ErrRepoRequired is returned when entering technical stages (plan/implement) on a project without a repository path.
var ErrRepoRequired = errors.New("进入技术方案前请先为项目绑定代码仓库目录")

// ReplyStageInput appends a human turn in multi-turn conversational alignment (clarify or plan).
type ReplyStageInput struct {
	RunID             string `json:"runId"`
	NodeKey           string `json:"nodeKey"` // clarify | plan
	Message           string `json:"message"`
	ExpectedAttemptID string `json:"expectedAttemptId,omitempty"`
	ModelAlias        string `json:"modelAlias,omitempty"`
	ReopenClarify     bool   `json:"reopenClarify,omitempty"`
	Async             bool   `json:"async,omitempty"`
}

// ConfirmStageInput explicitly freezes the current live draft of clarify (product agreement)
// or approves the current technical plan and kicks off implement->checker->review->accept.
type ConfirmStageInput struct {
	RunID             string                       `json:"runId"`
	NodeKey           string                       `json:"nodeKey"` // clarify | plan
	ExpectedAttemptID string                       `json:"expectedAttemptId,omitempty"`
	ConfirmedACIDs    []string                     `json:"confirmedAcIds"`
	AddACs            []domain.AcceptanceCriterion `json:"addAcs,omitempty"`
	AddDecisions      []domain.DecisionRecord      `json:"addDecisions,omitempty"`
	ExecutionPlan     *domain.ExecutionPlan        `json:"executionPlan,omitempty"`
	WorkspaceMode     domain.WorkspaceMode         `json:"workspaceMode,omitempty"`
	WorkspacePath     string                       `json:"workspacePath,omitempty"`
	UseWorktree       bool                         `json:"useWorktree,omitempty"`
	DisableWorktree   bool                         `json:"disableWorktree,omitempty"`
	PromptOverride    string                       `json:"promptOverride,omitempty"`
	ModelAlias        string                       `json:"modelAlias,omitempty"`
	AutoAdvance       bool                         `json:"autoAdvance,omitempty"`
	Async             bool                         `json:"async,omitempty"`
}

// ConfirmStageResult summarizes the outcome of confirming a product or technical draft.
type ConfirmStageResult struct {
	Task          domain.Task         `json:"task"`
	Run           domain.Run          `json:"run"`
	ConfirmedNode string              `json:"confirmedNode"`
	NextStarted   bool                `json:"nextStarted"`
	NextNodeKey   string              `json:"nextNodeKey,omitempty"`
	Attempt       *domain.NodeAttempt `json:"attempt,omitempty"`
}

// ReplyStage synchronously executes one conversational refinement turn on clarify or plan,
// reusing the same NodeActivation and attempting to resume the prior CLI session when provider matches.
func (e *Engine) ReplyStage(ctx context.Context, in ReplyStageInput) (domain.NodeAttempt, error) {
	prep, err := e.prepareReplyStage(ctx, in)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	if err := e.acquireRunLock(in.RunID, ""); err != nil {
		return domain.NodeAttempt{}, err
	}
	defer e.releaseRunLock(in.RunID)

	return e.executePreparedReplyLocked(ctx, prep)
}

// StartReplyStageAsync validates the reply and acquires the per-Run lock synchronously BEFORE returning 202.
func (e *Engine) StartReplyStageAsync(ctx context.Context, in ReplyStageInput) error {
	prep, err := e.prepareReplyStage(ctx, in)
	if err != nil {
		return err
	}
	if err := e.acquireRunLock(in.RunID, ""); err != nil {
		return err
	}
	bgCtx, cancel := newRunContext(10 * time.Minute)
	e.registerRunCancel(in.RunID, cancel)
	go func() {
		defer e.releaseRunLock(in.RunID)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("panic in StartReplyStageAsync", "runId", in.RunID, "nodeKey", in.NodeKey, "panic", r)
			}
		}()
		defer cancel(nil)
		if _, execErr := e.executePreparedReplyLocked(bgCtx, prep); execErr != nil {
			slog.Warn("async stage reply finished with error", "runId", in.RunID, "nodeKey", in.NodeKey, "err", execErr)
		}
	}()
	return nil
}

type preparedReply struct {
	run                 domain.Run
	nodeKey             string
	activationID        string
	resumeSessID        string
	convContext         string
	message             string
	modelAlias          string
	markDownstreamStale bool
}

func (e *Engine) prepareReplyStage(ctx context.Context, in ReplyStageInput) (preparedReply, error) {
	if in.NodeKey != "clarify" && in.NodeKey != "plan" {
		return preparedReply{}, fmt.Errorf("multi-turn reply is only supported on clarify and plan, got %q", in.NodeKey)
	}
	msg := strings.TrimSpace(in.Message)
	if msg == "" {
		return preparedReply{}, fmt.Errorf("回复内容不能为空")
	}

	run, err := e.store.GetRun(ctx, in.RunID)
	if err != nil {
		return preparedReply{}, err
	}
	stageKey := domain.StageKey(in.NodeKey)
	if !run.EffectiveFlow().HasStage(stageKey) {
		return preparedReply{}, fmt.Errorf("当前研发流程不包含阶段 %q", in.NodeKey)
	}
	proj, err := e.store.GetProject(ctx, run.ProjectID)
	if err != nil {
		return preparedReply{}, err
	}
	if stageKey == domain.StagePlan {
		if err := e.ensureRunWorkspaceBound(ctx, &run, proj); err != nil {
			return preparedReply{}, err
		}
		if err := e.enforceStagePreconditionsLocked(ctx, run, domain.Task{}, domain.StagePlan); err != nil {
			return preparedReply{}, err
		}
	}

	latestAct, hasLatestAct := e.latestStageActivation(ctx, run.ID, stageKey)
	if hasLatestAct && !in.ReopenClarify && latestAct.Status == domain.NodeStatusSkipped {
		return preparedReply{}, fmt.Errorf("%w: 当前阶段已跳过，如需修改请先点击重新进入本阶段", ErrStageConflict)
	}

	attempts, _ := e.store.ListNodeAttempts(ctx, run.ID)
	var stageAttempts []domain.NodeAttempt
	for _, a := range attempts {
		if hasLatestAct && !in.ReopenClarify && a.ActivationID != latestAct.ID {
			continue
		}
		if a.EffectiveStageKey() == stageKey && (a.StepKind == "" || a.StepKind == domain.StepKindAgent) && !a.Stale {
			stageAttempts = append(stageAttempts, a)
		}
	}

	var latest *domain.NodeAttempt
	if len(stageAttempts) > 0 {
		latest = &stageAttempts[len(stageAttempts)-1]
	}

	// Guard against stale tabs clicking reply on an older draft.
	if in.ExpectedAttemptID != "" && latest != nil && latest.ID != in.ExpectedAttemptID && !in.ReopenClarify {
		return preparedReply{}, fmt.Errorf("%w（期望 %s，最新 %s）", ErrStageConflict, in.ExpectedAttemptID, latest.ID)
	}

	prep := preparedReply{
		run:        run,
		nodeKey:    in.NodeKey,
		message:    msg,
		modelAlias: in.ModelAlias,
	}

	// If reopening clarify after it was already frozen or skipped (e.g. technical conflict from plan),
	// mark downstream plan/implement/review stale and start a fresh clarify activation round.
	reopenExisting := in.NodeKey == "clarify" && (in.ReopenClarify || (latest != nil && latest.Status == domain.NodeStatusSucceeded) || (hasLatestAct && latestAct.Status == domain.NodeStatusSkipped))
	if reopenExisting {
		prep.markDownstreamStale = true
		if len(stageAttempts) == 0 {
			for _, a := range attempts {
				if a.EffectiveStageKey() == domain.StageClarify && (a.StepKind == "" || a.StepKind == domain.StepKindAgent) && a.Status != domain.NodeStatusFailed {
					stageAttempts = append(stageAttempts, a)
				}
			}
		}
	} else if latest != nil {
		// Same active alignment round: reuse ActivationID so all turns stay grouped cleanly!
		prep.activationID = latest.ActivationID
		// Only resume CLI session if model alias wasn't switched to a different provider.
		if latest.SessionID != "" && in.ModelAlias == "" {
			prep.resumeSessID = latest.SessionID
		}
	}

	prep.convContext = buildConversationContext(stageAttempts, in.NodeKey)
	return prep, nil
}

func (e *Engine) executePreparedReplyLocked(ctx context.Context, prep preparedReply) (domain.NodeAttempt, error) {
	if prep.markDownstreamStale {
		reason := "产品需求已重新进入修订，下游技术方案与交付证据已标为过期"
		e.invalidateDownstreamLocked(ctx, prep.run, domain.StageClarify, reason, true)
	}

	trig := "reply"
	action := StageActionResumeReply
	forceNew := false
	if prep.markDownstreamStale {
		trig = "reopen_conflict"
		action = StageActionStart
		forceNew = true
	}
	return e.runStageLocked(ctx, RunStageInput{
		RunID:               prep.run.ID,
		StageKey:            domain.StageKey(prep.nodeKey),
		ActivationID:        prep.activationID,
		ForceNewActivation:  forceNew,
		TriggeredBy:         trig,
		Action:              action,
		PromptOverride:      prep.message,
		ConversationContext: prep.convContext,
		ResumeSessionID:     prep.resumeSessID,
		ModelAlias:          prep.modelAlias,
	})
}

// ConfirmStage explicitly freezes the live product draft (clarify) or approves the technical plan (plan).
// When Async=true and downstream work is triggered (plan->implement or clarify->plan), it acquires the lock
// synchronously and launches downstream work in background.
func (e *Engine) ConfirmStage(ctx context.Context, in ConfirmStageInput) (ConfirmStageResult, error) {
	if in.NodeKey != "clarify" && in.NodeKey != "plan" {
		return ConfirmStageResult{}, fmt.Errorf("confirm is only supported on clarify and plan, got %q", in.NodeKey)
	}

	run, err := e.store.GetRun(ctx, in.RunID)
	if err != nil {
		return ConfirmStageResult{}, err
	}
	task, err := e.store.GetTask(ctx, run.TaskID)
	if err != nil {
		return ConfirmStageResult{}, err
	}
	proj, err := e.store.GetProject(ctx, run.ProjectID)
	if err != nil {
		return ConfirmStageResult{}, err
	}

	disableWT := resolveDisableWorktree(run, in.WorkspaceMode, in.DisableWorktree, in.UseWorktree)
	if err := e.acquireRunLock(run.ID, ""); err != nil {
		return ConfirmStageResult{}, err
	}
	releaseLockOnReturn := true
	defer func() {
		if releaseLockOnReturn {
			e.releaseRunLock(run.ID)
		}
	}()

	// Re-read under lock to ensure latest draft agent attempt matches current activation and expectedAttemptId.
	if task.Status == domain.TaskStatusAccepted {
		return ConfirmStageResult{}, fmt.Errorf("%w: 任务已验收通过", ErrInvalidAdvance)
	}
	targetStage := domain.StageKey(in.NodeKey)
	latestAct, hasLatestAct := e.latestStageActivation(ctx, run.ID, targetStage)
	if hasLatestAct && latestAct.Status == domain.NodeStatusSkipped {
		return ConfirmStageResult{}, fmt.Errorf("%w: 当前阶段已被跳过，无法确认过期草案", ErrStageConflict)
	}
	attempts, err := e.store.ListNodeAttempts(ctx, run.ID)
	if err != nil {
		return ConfirmStageResult{}, err
	}
	var latest *domain.NodeAttempt
	for i := len(attempts) - 1; i >= 0; i-- {
		a := attempts[i]
		if hasLatestAct && a.ActivationID != latestAct.ID {
			continue
		}
		isDraftAgent := a.EffectiveStageKey() == targetStage && (a.StepKind == "" || a.StepKind == domain.StepKindAgent)
		if isDraftAgent && !a.Stale && a.Status != domain.NodeStatusFailed && a.Status != domain.NodeStatusRunning {
			latest = &attempts[i]
			break
		}
	}
	if latest == nil {
		return ConfirmStageResult{}, fmt.Errorf("%w: 当前阶段尚无已产出的草案可供确认", ErrInvalidAdvance)
	}
	if in.ExpectedAttemptID != "" && latest.ID != in.ExpectedAttemptID {
		return ConfirmStageResult{}, fmt.Errorf("%w（期望 %s，最新 %s）", ErrStageConflict, in.ExpectedAttemptID, latest.ID)
	}

	now := time.Now().UTC()

	if in.NodeKey == "clarify" {
		if runtime.IsInvalidFallbackClarifyPayload(latest.GatePayloadJSON, latest.ResolvedProvider == "import") {
			return ConfirmStageResult{}, fmt.Errorf("%w: 当前草案仅包含执行异常说明，并非有效需求文档，请重新生成后再定稿", ErrInvalidAdvance)
		}
		if err := e.validateStageVerificationStepsLocked(ctx, run, latestAct, attempts, *latest, "需求澄清"); err != nil {
			return ConfirmStageResult{}, err
		}
		// Apply the confirmed live product draft to Task.Agreement and bump AgreementVersion!
		var parsed struct {
			DraftMarkdown       string          `json:"draft_markdown"`
			Restatement         string          `json:"restatement"`
			UserStories         []string        `json:"user_stories"`
			InScope             []string        `json:"in_scope"`
			OutOfScope          []string        `json:"out_of_scope"`
			ACs                 json.RawMessage `json:"acs"`
			InferredAssumptions []string        `json:"inferred_assumptions"`
		}
		_ = json.Unmarshal([]byte(latest.GatePayloadJSON), &parsed)

		specMD := strings.TrimSpace(parsed.DraftMarkdown)
		if specMD == "" {
			specMD = runtime.ComposeClarifyMarkdown(parsed.Restatement, parsed.UserStories, parsed.InScope, parsed.OutOfScope)
		}
		summary := strings.TrimSpace(parsed.Restatement)
		if summary == "" && specMD != "" {
			summary = runtime.ExtractSummaryFromMarkdown(specMD)
		}

		parsedACs := runtime.ParseFlexibleACs(parsed.ACs)
		replaceACs := make([]domain.AcceptanceCriterion, 0, len(parsedACs))
		confirmedSet := make(map[string]bool, len(in.ConfirmedACIDs))
		for _, id := range in.ConfirmedACIDs {
			confirmedSet[id] = true
		}
		for i, ac := range parsedACs {
			if ac.ID == "" {
				ac.ID = fmt.Sprintf("AC-%d", i+1)
			}
			if ac.Source == "" {
				ac.Source = "original"
			}
			if in.ConfirmedACIDs != nil {
				ac.Confirmed = confirmedSet[ac.ID]
			} else {
				// Backward-compatible default when confirmedAcIds is omitted: confirm all scenarios in the approved draft.
				ac.Confirmed = true
			}
			replaceACs = append(replaceACs, ac)
		}

		addDecisions := extractClarifyDecisionsFromAttempts(attempts, latest.ActivationID)
		for _, d := range in.AddDecisions {
			prompt := strings.TrimSpace(d.Prompt)
			answer := strings.TrimSpace(d.Answer)
			if prompt == "" || answer == "" {
				continue
			}
			if d.DecidedAt.IsZero() {
				d.DecidedAt = now
			}
			if strings.TrimSpace(d.QuestionID) == "" {
				d.QuestionID = fmt.Sprintf("Q-%d", len(addDecisions)+1)
			}
			d.Prompt = prompt
			d.Answer = answer
			addDecisions = append(addDecisions, d)
		}

		updatedTask, updErr := e.UpdateAgreement(ctx, UpdateAgreementInput{
			TaskID:          task.ID,
			Summary:         summary,
			SpecMarkdown:    specMD,
			UserStories:     parsed.UserStories,
			Scope:           parsed.InScope,
			OutOfScope:      parsed.OutOfScope,
			OpenAssumptions: parsed.InferredAssumptions,
			ReplaceACs:      replaceACs,
			AddACs:          in.AddACs,
			AddDecisions:    addDecisions,
			SourceNodeKey:   "clarify",
			SourceAttemptID: latest.ID,
		})
		if updErr != nil {
			return ConfirmStageResult{}, updErr
		}
		task = updatedTask
		task.Status = domain.TaskStatusPlanning
		task.UpdatedAt = now
		_ = e.store.UpdateTask(ctx, task)

		// Mark the confirmed clarify attempt & activation succeeded and close pending clarify gate.
		latest.Status = domain.NodeStatusSucceeded
		latest.AgreementVersion = task.AgreementVersion
		latest.Stale = false
		latest.StaleReason = ""
		_ = e.store.UpdateNodeAttempt(ctx, *latest)
		if act, actErr := e.store.GetNodeActivation(ctx, latest.ActivationID); actErr == nil {
			act.Status = domain.NodeStatusSucceeded
			act.UpdatedAt = now
			_ = e.store.UpdateNodeActivation(ctx, act)
		}
		e.resolvePendingGatesForNode(ctx, run.ID, "clarify", now)

		run.Status = domain.RunStatusPending
		run.UpdatedAt = now
		_ = e.store.UpdateRun(ctx, run)

		frozenMsg := fmt.Sprintf("产品需求已定稿冻结（口径 v%d）", task.AgreementVersion)
		if !in.AutoAdvance {
			frozenMsg = fmt.Sprintf("产品需求已定稿冻结（口径 v%d），等待技术负责人发起技术方案", task.AgreementVersion)
		}
		e.emitRunSystemEvent(ctx, run.ID, latest.ID, map[string]any{
			"event":            "clarify_frozen",
			"nodeKey":          "clarify",
			"agreementVersion": task.AgreementVersion,
			"message":          frozenMsg,
		})

		res := ConfirmStageResult{
			Task:          task,
			Run:           run,
			ConfirmedNode: "clarify",
		}

		// Advance directly into the next non-skipped L1 stage in the DeliveryFlow.
		if in.AutoAdvance {
			flow := run.EffectiveFlow()
			actsAfter, _ := e.store.ListNodeActivations(ctx, run.ID)
			skippedMap := skippedStageSet(actsAfter)
			if nextStage, hasNext := nextActiveStageInFlow(flow, domain.StageClarify, skippedMap); hasNext && nextStage.Key != domain.StageAccept {
				if (nextStage.Key != domain.StagePlan && nextStage.Key != domain.StageImplement) || e.ensureRunWorkspaceBound(ctx, &run, proj) == nil {
					nextIn := RunStageInput{
						RunID:           run.ID,
						StageKey:        nextStage.Key,
						TriggeredBy:     "edge",
						Action:          StageActionStart,
						ModelAlias:      in.ModelAlias,
						PromptOverride:  in.PromptOverride,
						DisableWorktree: disableWT,
					}
					res.NextStarted = true
					res.NextNodeKey = string(nextStage.Key)
					if in.Async {
						releaseLockOnReturn = false
						bgCtx, cancel := newRunContext(20 * time.Minute)
						e.registerRunCancel(run.ID, cancel)
						go func() {
							defer e.releaseRunLock(run.ID)
							defer func() {
								if r := recover(); r != nil {
									slog.Error("panic in clarify autoAdvance", "runId", run.ID, "next", nextStage.Key, "panic", r)
								}
							}()
							defer cancel(nil)
							_, _ = e.runStageLocked(bgCtx, nextIn)
						}()
					} else {
						nextAtt, nextErr := e.runStageLocked(ctx, nextIn)
						if nextErr != nil {
							return res, nextErr
						}
						res.Attempt = &nextAtt
					}
				}
			}
		}
		return res, nil
	}

	// nodeKey == "plan": approve technical plan WITHOUT bumping product AgreementVersion!
	if runtime.IsInvalidFallbackPlanPayload(latest.GatePayloadJSON) {
		return ConfirmStageResult{}, fmt.Errorf("%w: 当前方案仅包含执行异常说明，并非有效技术方案，请重新生成后再批准", ErrInvalidAdvance)
	}
	if latest.AgreementVersion > 0 && latest.AgreementVersion < task.AgreementVersion {
		return ConfirmStageResult{}, fmt.Errorf("%w: 该技术方案基于旧产品口径 v%d（当前 v%d），请先基于最新需求重新生成方案", ErrStageConflict, latest.AgreementVersion, task.AgreementVersion)
	}
	if err := e.validateStageVerificationStepsLocked(ctx, run, latestAct, attempts, *latest, "技术方案"); err != nil {
		return ConfirmStageResult{}, err
	}
	// Prepare every fallible read and workspace check before committing approval.
	originalRun := run
	if strings.TrimSpace(run.WorkspacePath) == "" {
		if strings.TrimSpace(proj.RepoPath) == "" {
			return ConfirmStageResult{}, ErrRepoRequired
		}
		run.WorkspacePath = strings.TrimSpace(proj.RepoPath)
	}
	if in.WorkspaceMode != "" || strings.TrimSpace(in.WorkspacePath) != "" {
		if err := prepareRunWorkspaceOverride(ctx, &run, proj, in.WorkspaceMode, in.WorkspacePath); err != nil {
			return ConfirmStageResult{}, err
		}
		disableWT = resolveDisableWorktree(run, in.WorkspaceMode, in.DisableWorktree, in.UseWorktree)
	}
	flow := run.EffectiveFlow()
	actsAfter, err := e.store.ListNodeActivations(ctx, run.ID)
	if err != nil {
		return ConfirmStageResult{}, err
	}
	nextKey := domain.StageImplement
	if nextStage, hasNext := nextActiveStageInFlow(flow, domain.StagePlan, skippedStageSet(actsAfter)); hasNext && nextStage.Key != domain.StageAccept {
		nextKey = nextStage.Key
	}
	var implAct domain.NodeActivation
	var planNodes []domain.StagePlanNode
	if nextKey == domain.StageImplement {
		normPlan, defaultSOP, subSnapshots, prepErr := e.resolveAndFreezeImplementPlan(ctx, proj, task, run, *latest, in.ExecutionPlan)
		if prepErr != nil {
			return ConfirmStageResult{}, prepErr
		}
		round := 1
		for _, a := range actsAfter {
			if a.EffectiveStageKey() == domain.StageImplement && a.Round >= round {
				round = a.Round + 1
			}
		}
		implAct, planNodes, err = e.prepareFrozenImplementActivation(ctx, run, normPlan, defaultSOP, subSnapshots, round, "edge")
		if err != nil {
			return ConfirmStageResult{}, err
		}
	}
	approvedAttempt := *latest
	approvedAttempt.Status = domain.NodeStatusSucceeded
	approvedActivation, err := e.store.GetNodeActivation(ctx, latest.ActivationID)
	if err != nil {
		return ConfirmStageResult{}, err
	}
	approvedActivation.Status = domain.NodeStatusSucceeded
	approvedActivation.UpdatedAt = now
	runChanged := run.WorkspacePath != originalRun.WorkspacePath || run.WorkspaceMode != originalRun.WorkspaceMode ||
		run.WorktreeBranch != originalRun.WorktreeBranch || run.BaseCommit != originalRun.BaseCommit ||
		run.CurrentHeadCommit != originalRun.CurrentHeadCommit || (originalRun.RepoWorkspaces != nil && run.RepoWorkspaces == nil)
	if runChanged {
		run.UpdatedAt = now
	}
	if err := e.store.WithTransaction(ctx, func(tx repo.Store) error {
		if err := tx.UpdateNodeAttempt(ctx, approvedAttempt); err != nil {
			return err
		}
		if err := tx.UpdateNodeActivation(ctx, approvedActivation); err != nil {
			return err
		}
		if err := resolvePendingGatesForNode(ctx, tx, run.ID, "plan", now); err != nil {
			return err
		}
		if implAct.ID != "" {
			if err := tx.CreateNodeActivation(ctx, implAct); err != nil {
				return err
			}
			for _, node := range planNodes {
				if err := tx.CreateStagePlanNode(ctx, node); err != nil {
					return err
				}
			}
		}
		if runChanged {
			return tx.UpdateRun(ctx, run)
		}
		return nil
	}); err != nil {
		return ConfirmStageResult{}, err
	}
	preCreatedActivationID := implAct.ID

	e.emitRunSystemEvent(ctx, run.ID, latest.ID, map[string]any{
		"event":    "plan_approved",
		"stageKey": domain.StagePlan,
		"nodeKey":  "plan",
		"message":  fmt.Sprintf("技术施工方案已批准，正在进入下一阶段「%s」…", domain.StageDisplayName(nextKey)),
	})

	deliveryIn := RunStageInput{
		RunID:           run.ID,
		StageKey:        nextKey,
		ActivationID:    preCreatedActivationID,
		TriggeredBy:     "edge",
		Action:          StageActionStart,
		PromptOverride:  in.PromptOverride,
		ModelAlias:      in.ModelAlias,
		DisableWorktree: disableWT,
	}

	res := ConfirmStageResult{
		Task:          task,
		Run:           run,
		ConfirmedNode: "plan",
		NextStarted:   true,
		NextNodeKey:   string(nextKey),
	}

	if in.Async {
		releaseLockOnReturn = false
		bgCtx, cancel := newRunContext(20 * time.Minute)
		e.registerRunCancel(run.ID, cancel)
		go func() {
			defer e.releaseRunLock(run.ID)
			defer func() {
				if r := recover(); r != nil {
					slog.Error("panic in plan confirm advance", "runId", run.ID, "panic", r)
				}
			}()
			defer cancel(nil)
			if _, execErr := e.runStageLocked(bgCtx, deliveryIn); execErr != nil {
				slog.Warn("plan confirm advance finished with error", "runId", run.ID, "err", execErr)
			}
		}()
		return res, nil
	}

	att, execErr := e.runStageLocked(ctx, deliveryIn)
	res.Attempt = &att
	return res, execErr
}

func (e *Engine) ensureRunWorkspaceBound(ctx context.Context, run *domain.Run, proj domain.Project) error {
	if strings.TrimSpace(run.WorkspacePath) != "" {
		return nil
	}
	if strings.TrimSpace(proj.RepoPath) != "" {
		run.WorkspacePath = strings.TrimSpace(proj.RepoPath)
		run.UpdatedAt = time.Now().UTC()
		return e.store.UpdateRun(ctx, *run)
	}
	return ErrRepoRequired
}

func (e *Engine) resolvePendingGatesForNode(ctx context.Context, runID, nodeKey string, now time.Time) {
	_ = resolvePendingGatesForNode(ctx, e.store, runID, nodeKey, now)
}

func resolvePendingGatesForNode(ctx context.Context, store repo.Store, runID, nodeKey string, now time.Time) error {
	gates, err := store.ListHumanGatesByRun(ctx, runID)
	if err != nil {
		return err
	}
	for _, g := range gates {
		if g.NodeKey == nodeKey && g.Status == domain.HumanGatePending {
			g.Status = domain.HumanGateResolved
			g.ResolvedAt = &now
			if err := store.UpdateHumanGate(ctx, g); err != nil {
				return err
			}
		}
	}
	return nil
}

// upsertStageHumanGate maintains at most one pending HumanGate per (run, stageKey),
// updating it in place across multi-turn refinements so stale duplicate cards never pile up.
func (e *Engine) upsertStageHumanGate(ctx context.Context, stageKey domain.StageKey, task domain.Task, run domain.Run, attempt domain.NodeAttempt, raw json.RawMessage) error {
	var parsed struct {
		AssistantReply string                    `json:"assistant_reply"`
		DraftMarkdown  string                    `json:"draft_markdown"`
		PlanMarkdown   string                    `json:"plan_markdown"`
		Restatement    string                    `json:"restatement"`
		Summary        string                    `json:"summary"`
		Questions      []domain.DecisionQuestion `json:"questions"`
	}
	_ = json.Unmarshal(raw, &parsed)
	summary := strings.TrimSpace(parsed.AssistantReply)
	if summary == "" {
		summary = strings.TrimSpace(parsed.Restatement)
	}
	if summary == "" {
		summary = strings.TrimSpace(parsed.Summary)
	}
	if summary == "" && strings.TrimSpace(parsed.DraftMarkdown) != "" {
		summary = runtime.ExtractSummaryFromMarkdown(parsed.DraftMarkdown)
	}
	if summary == "" && strings.TrimSpace(parsed.PlanMarkdown) != "" {
		summary = runtime.ExtractSummaryFromMarkdown(parsed.PlanMarkdown)
	}
	now := time.Now().UTC()

	// Cancel/supersede any older pending gate for the same stageKey so only the latest draft card stays pending.
	stageKeyStr := string(stageKey)
	if stageKeyStr == "" {
		stageKeyStr = attempt.NodeKey
	}
	if existing, err := e.store.ListHumanGatesByRun(ctx, run.ID); err == nil {
		for _, g := range existing {
			if g.NodeKey == stageKeyStr && g.Status == domain.HumanGatePending {
				g.Status = domain.HumanGateCancelled
				g.ResolvedAt = &now
				_ = e.store.UpdateHumanGate(ctx, g)
			}
		}
	}

	title := "产品需求草案 · 待确认或继续补充"
	if stageKey == domain.StagePlan || attempt.NodeKey == "plan" {
		title = "技术施工方案 · 待确认或继续调整"
	}
	gate := domain.HumanGate{
		ID:                uuid.NewString(),
		TaskID:            task.ID,
		RunID:             run.ID,
		NodeKey:           stageKeyStr,
		AttemptID:         attempt.ID,
		Title:             title,
		Summary:           summary,
		Questions:         parsed.Questions,
		Status:            domain.HumanGatePending,
		ResolvesAgreement: stageKey == domain.StageClarify,
		CreatedAt:         now,
	}
	if err := e.store.CreateHumanGate(ctx, gate); err != nil {
		return err
	}
	return e.store.AppendBreakpointEvent(ctx, domain.BreakpointEvent{
		ID:        uuid.NewString(),
		TaskID:    task.ID,
		RunID:     run.ID,
		NodeKey:   stageKeyStr,
		Kind:      domain.BreakpointWaitingHuman,
		Summary:   fmt.Sprintf("阶段 %s 产出草案 v%d，等待继续对话或确认定稿", stageKeyStr, attempt.AttemptNumber),
		CreatedAt: now,
	})
}

func isInvalidFallbackAttemptPayload(a domain.NodeAttempt, nodeKey string) bool {
	if a.GatePayloadJSON == "" {
		return false
	}
	if nodeKey == "clarify" {
		return runtime.IsInvalidFallbackClarifyPayload(a.GatePayloadJSON, a.ResolvedProvider == "import")
	}
	if nodeKey == "plan" {
		return runtime.IsInvalidFallbackPlanPayload(a.GatePayloadJSON)
	}
	return false
}

func extractClarifyDecisionsFromAttempts(attempts []domain.NodeAttempt, activationID string) []domain.DecisionRecord {
	var stageAttempts []domain.NodeAttempt
	for _, a := range attempts {
		if activationID != "" && a.ActivationID != activationID {
			continue
		}
		if a.EffectiveStageKey() == domain.StageClarify && (a.StepKind == "" || a.StepKind == domain.StepKindAgent) && !a.Stale {
			stageAttempts = append(stageAttempts, a)
		}
	}
	if len(stageAttempts) == 0 {
		return nil
	}

	var out []domain.DecisionRecord
	seen := make(map[string]int)
	for idx, a := range stageAttempts {
		override := strings.TrimSpace(a.PromptOverride)
		if override == "" || !strings.Contains(override, "已确认的业务决策") {
			continue
		}

		var prevQuestions []domain.DecisionQuestion
		if idx > 0 && stageAttempts[idx-1].GatePayloadJSON != "" {
			var prev struct {
				Questions []domain.DecisionQuestion `json:"questions"`
			}
			_ = json.Unmarshal([]byte(stageAttempts[idx-1].GatePayloadJSON), &prev)
			prevQuestions = prev.Questions
		}

		inDecisionBlock := false
		for _, rawLine := range strings.Split(strings.ReplaceAll(override, "\r\n", "\n"), "\n") {
			line := strings.TrimSpace(rawLine)
			if strings.Contains(line, "已确认的业务决策") {
				inDecisionBlock = true
				continue
			}
			if !inDecisionBlock {
				continue
			}
			if line == "" {
				break
			}
			if !strings.HasPrefix(line, "- ") {
				break
			}
			body := strings.TrimSpace(strings.TrimPrefix(line, "- "))
			var qID, prompt, answer string
			for _, q := range prevQuestions {
				question := strings.TrimSpace(q.Prompt)
				if rest, ok := strings.CutPrefix(body, question+"："); ok && question != "" {
					prompt = question
					answer = rest
					qID = q.ID
					break
				}
			}
			if prompt == "" {
				var found bool
				prompt, answer, found = strings.Cut(body, "：")
				if !found {
					prompt, answer, _ = strings.Cut(body, ":")
				}
			}
			prompt = strings.TrimSpace(prompt)
			answer = strings.TrimSpace(answer)
			if prompt == "" || answer == "" {
				continue
			}
			if qID == "" {
				qID = fmt.Sprintf("Q-%d", len(out)+1)
			}
			rec := domain.DecisionRecord{
				QuestionID: qID,
				Prompt:     prompt,
				Answer:     answer,
				DecidedAt:  a.StartedAt,
			}
			if existingIdx, ok := seen[prompt]; ok {
				out[existingIdx] = rec
			} else {
				seen[prompt] = len(out)
				out = append(out, rec)
			}
		}
	}
	return out
}

func buildConversationContext(priorAttempts []domain.NodeAttempt, nodeKey string) string {
	if len(priorAttempts) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## 本阶段历史对话与上一版草案（你必须在上一版基础上增量修订，不要推翻已对齐内容）\n")
	var lastValidPayload string
	for _, a := range priorAttempts {
		if strings.TrimSpace(a.PromptOverride) != "" {
			fmt.Fprintf(&b, "- [用户第 %d 轮补充] %s\n", a.AttemptNumber, strings.TrimSpace(a.PromptOverride))
		}
		if a.GatePayloadJSON != "" && !isInvalidFallbackAttemptPayload(a, nodeKey) {
			lastValidPayload = a.GatePayloadJSON
			var brief struct {
				AssistantReply string `json:"assistant_reply"`
				Restatement    string `json:"restatement"`
				Summary        string `json:"summary"`
			}
			_ = json.Unmarshal([]byte(a.GatePayloadJSON), &brief)
			reply := strings.TrimSpace(brief.AssistantReply)
			if reply == "" {
				reply = strings.TrimSpace(brief.Restatement)
			}
			if reply == "" {
				reply = strings.TrimSpace(brief.Summary)
			}
			if reply != "" {
				if a.ResolvedProvider == "import" {
					fmt.Fprintf(&b, "- [外部导入初始草案] %s\n", reply)
				} else {
					fmt.Fprintf(&b, "- [AI 第 %d 轮回复] %s\n", a.AttemptNumber, reply)
				}
			}
		}
	}
	if lastValidPayload != "" {
		fmt.Fprintf(&b, "\n### 上一版完整 %s 草案 JSON（请在此基础上按用户最新消息精准更新，保留原文重要细节）\n```json\n%s\n```\n", nodeKey, clipText(lastValidPayload, 16000))
	}
	return b.String()
}

// Re-export FormatSnapshotShort helper cleanly for internal callers.

func (e *Engine) resolveAndFreezeImplementPlan(
	ctx context.Context,
	proj domain.Project,
	task domain.Task,
	run domain.Run,
	planAttempt domain.NodeAttempt,
	override *domain.ExecutionPlan,
) (domain.ExecutionPlan, domain.StageSOP, map[string]domain.StageSOP, error) {
	cat := e.buildPlanCatalog(ctx, proj, task)

	var candidate domain.ExecutionPlan
	hasExplicit := false
	if override != nil {
		candidate = *override
		hasExplicit = true
	} else if planAttempt.GatePayloadJSON != "" {
		var payloadMap map[string]json.RawMessage
		if err := json.Unmarshal([]byte(planAttempt.GatePayloadJSON), &payloadMap); err == nil {
			if rawEP, ok := payloadMap["execution_plan"]; ok && len(rawEP) > 0 && string(rawEP) != "null" {
				if err := json.Unmarshal(rawEP, &candidate); err != nil {
					return domain.ExecutionPlan{}, domain.StageSOP{}, nil, fmt.Errorf("%w: 技术方案中的 execution_plan 格式不合法: %v", ErrInvalidAdvance, err)
				}
				hasExplicit = true
			}
		}
	}
	if !hasExplicit {
		objective := strings.TrimSpace(task.Title)
		if objective == "" {
			objective = "按已批准技术方案执行开发实现与自检"
		}
		candidate = domain.ExecutionPlan{
			Version: 1,
			Summary: objective,
			Nodes: []domain.PlanNodeSpec{{
				ID:        "impl-default",
				Title:     "默认开发实现",
				Kind:      domain.PlanNodeKindSubSOP,
				SOPKey:    domain.SOPKeyDefault,
				Objective: objective,
			}},
		}
	}

	normPlan, _, err := domain.ValidateExecutionPlan(&candidate, cat)
	if err != nil {
		return domain.ExecutionPlan{}, domain.StageSOP{}, nil, fmt.Errorf("%w: %v", ErrInvalidAdvance, err)
	}

	allSOPs, err := e.store.ListStageSOPsByStage(ctx, proj.ID, domain.StageImplement)
	if err != nil {
		return domain.ExecutionPlan{}, domain.StageSOP{}, nil, err
	}
	sopByKey := make(map[string]domain.StageSOP, len(allSOPs))
	for _, s := range allSOPs {
		sopByKey[s.EffectiveSOPKey()] = s
	}
	defaultSOP := e.ResolveStageSOP(ctx, proj.ID, domain.StageImplement, run.TemplateSnapshot)

	subSnapshots := make(map[string]domain.StageSOP)
	subSnapshots[domain.SOPKeyDefault] = defaultSOP
	for _, n := range normPlan.Nodes {
		if n.EffectiveKind() != domain.PlanNodeKindSubSOP {
			continue
		}
		k := n.EffectiveSOPKey()
		if k == domain.SOPKeyDefault {
			continue
		}
		s, ok := sopByKey[k]
		if !ok || len(s.Steps) == 0 {
			return domain.ExecutionPlan{}, domain.StageSOP{}, nil, fmt.Errorf("%w: 工作包 %q 引用的开发模板 %q 已不存在或无步骤", ErrInvalidAdvance, n.ID, k)
		}
		subSnapshots[k] = s
	}
	if fg, hasFG := sopByKey[domain.SOPKeyFinalGate]; hasFG && len(fg.Steps) > 0 {
		subSnapshots[domain.SOPKeyFinalGate] = fg
	}
	return normPlan, defaultSOP, subSnapshots, nil
}

func (e *Engine) prepareFrozenImplementActivation(
	ctx context.Context,
	run domain.Run,
	plan domain.ExecutionPlan,
	defaultSOP domain.StageSOP,
	subSnapshots map[string]domain.StageSOP,
	round int,
	triggeredBy string,
) (domain.NodeActivation, []domain.StagePlanNode, error) {
	batches, err := domain.ComputePlanBatches(plan.Nodes)
	if err != nil {
		return domain.NodeActivation{}, nil, err
	}
	proj, err := e.store.GetProject(ctx, run.ProjectID)
	if err != nil {
		return domain.NodeActivation{}, nil, err
	}
	harnessSnap, err := e.freezeStageHarnessSnapshot(ctx, proj, domain.StageImplement, defaultSOP, &plan, subSnapshots)
	if err != nil {
		return domain.NodeActivation{}, nil, err
	}
	now := time.Now().UTC()
	act := domain.NodeActivation{
		ID:              uuid.NewString(),
		RunID:           run.ID,
		NodeKey:         string(domain.StageImplement),
		StageKey:        domain.StageImplement,
		SOPSnapshot:     &defaultSOP,
		ExecutionPlan:   &plan,
		SubSOPSnapshots: subSnapshots,
		HarnessSnapshot: harnessSnap,
		BranchKey:       "main",
		WorkspacePath:   run.WorkspacePath,
		Round:           round,
		Status:          domain.NodeStatusPending,
		TriggeredBy:     triggeredBy,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	var nodes []domain.StagePlanNode
	for _, n := range plan.Nodes {
		pn := domain.StagePlanNode{
			ID:           uuid.NewString(),
			ActivationID: act.ID,
			RunID:        run.ID,
			StageKey:     domain.StageImplement,
			NodeKey:      n.ID,
			Spec:         n,
			BatchIndex:   batches[n.ID],
			Status:       domain.PlanNodeStatusPending,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		nodes = append(nodes, pn)
	}
	return act, nodes, nil
}

var _ = runtime.FormatSnapshotShort
