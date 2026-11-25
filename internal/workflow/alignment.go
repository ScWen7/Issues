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
	ConfirmedACIDs    []string                     `json:"confirmedAcIds,omitempty"`
	AddACs            []domain.AcceptanceCriterion `json:"addAcs,omitempty"`
	UseWorktree       bool                         `json:"useWorktree,omitempty"`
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
	go func() {
		defer e.releaseRunLock(in.RunID)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("panic in StartReplyStageAsync", "runId", in.RunID, "nodeKey", in.NodeKey, "panic", r)
			}
		}()
		bgCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if _, execErr := e.executePreparedReplyLocked(bgCtx, prep); execErr != nil {
			slog.Warn("async stage reply finished with error", "runId", in.RunID, "nodeKey", in.NodeKey, "err", execErr)
		}
	}()
	return nil
}

type preparedReply struct {
	run          domain.Run
	nodeKey      string
	activationID string
	resumeSessID string
	convContext  string
	message      string
	modelAlias   string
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
	if _, ok := run.TemplateSnapshot.NodeByKey(in.NodeKey); !ok {
		return preparedReply{}, fmt.Errorf("当前流程不包含阶段 %q", in.NodeKey)
	}
	proj, err := e.store.GetProject(ctx, run.ProjectID)
	if err != nil {
		return preparedReply{}, err
	}
	if in.NodeKey == "plan" {
		if err := e.ensureRunWorkspaceBound(ctx, &run, proj); err != nil {
			return preparedReply{}, err
		}
	}

	attempts, _ := e.store.ListNodeAttempts(ctx, run.ID)
	var stageAttempts []domain.NodeAttempt
	for _, a := range attempts {
		if a.NodeKey == in.NodeKey && !a.Stale {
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

	// If reopening clarify after it was already frozen (e.g. technical conflict from plan),
	// mark downstream plan/implement/review stale and start a fresh clarify activation round.
	if in.NodeKey == "clarify" && (in.ReopenClarify || (latest != nil && latest.Status == domain.NodeStatusSucceeded)) {
		prep.markDownstreamStale = true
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
		reason := "产品需求已重新进入多轮修订，下游技术方案与交付证据已标为过期"
		downstream := prep.run.TemplateSnapshot.DownstreamKeys("clarify")
		if len(downstream) > 0 {
			_ = e.store.MarkAttemptsStale(ctx, prep.run.ID, downstream, reason)
		}
		if receipts, err := e.store.ListDeliveryReceiptsByTask(ctx, prep.run.TaskID); err == nil {
			for _, rc := range receipts {
				if rc.RunID == prep.run.ID && !rc.Stale {
					rc.Stale = true
					rc.StaleReason = reason
					_ = e.store.UpdateDeliveryReceipt(ctx, rc)
				}
			}
		}
	}

	trig := "reply"
	if prep.markDownstreamStale {
		trig = "reopen_conflict"
	}
	return e.executeNodeLocked(ctx, ExecuteNodeInput{
		RunID:               prep.run.ID,
		NodeKey:             prep.nodeKey,
		ActivationID:        prep.activationID,
		TriggeredBy:         trig,
		ModelAlias:          prep.modelAlias,
		PromptOverride:      prep.message,
		ResumeSession:       prep.resumeSessID,
		ConversationContext: prep.convContext,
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

	lockDir := ""
	if in.NodeKey == "plan" && !in.UseWorktree {
		lockDir = run.WorkspacePath
	}
	if err := e.acquireRunLock(run.ID, lockDir); err != nil {
		return ConfirmStageResult{}, err
	}
	releaseLockOnReturn := true
	defer func() {
		if releaseLockOnReturn {
			e.releaseRunLock(run.ID)
		}
	}()

	// Re-read under lock to ensure latest attempt matches expectedAttemptId.
	attempts, err := e.store.ListNodeAttempts(ctx, run.ID)
	if err != nil {
		return ConfirmStageResult{}, err
	}
	var latest *domain.NodeAttempt
	for i := len(attempts) - 1; i >= 0; i-- {
		a := attempts[i]
		if a.NodeKey == in.NodeKey && !a.Stale && a.Status != domain.NodeStatusFailed && a.Status != domain.NodeStatusRunning {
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
		// Apply the confirmed live product draft to Task.Agreement and bump AgreementVersion!
		var parsed struct {
			Restatement         string                       `json:"restatement"`
			UserStories         []string                     `json:"user_stories"`
			InScope             []string                     `json:"in_scope"`
			OutOfScope          []string                     `json:"out_of_scope"`
			ACs                 []domain.AcceptanceCriterion `json:"acs"`
			InferredAssumptions []string                     `json:"inferred_assumptions"`
		}
		_ = json.Unmarshal([]byte(latest.GatePayloadJSON), &parsed)

		replaceACs := make([]domain.AcceptanceCriterion, 0, len(parsed.ACs))
		confirmedSet := make(map[string]bool, len(in.ConfirmedACIDs))
		for _, id := range in.ConfirmedACIDs {
			confirmedSet[id] = true
		}
		for i, ac := range parsed.ACs {
			if ac.ID == "" {
				ac.ID = fmt.Sprintf("AC-%d", i+1)
			}
			if ac.Source == "" {
				ac.Source = "original"
			}
			if len(in.ConfirmedACIDs) > 0 {
				ac.Confirmed = confirmedSet[ac.ID]
			} else {
				// Explicit freeze by product owner confirms all scenarios in the approved draft,
				// keeping inferred assumptions noted cleanly.
				ac.Confirmed = true
			}
			replaceACs = append(replaceACs, ac)
		}

		updatedTask, updErr := e.UpdateAgreement(ctx, UpdateAgreementInput{
			TaskID:          task.ID,
			Summary:         strings.TrimSpace(parsed.Restatement),
			UserStories:     parsed.UserStories,
			Scope:           parsed.InScope,
			OutOfScope:      parsed.OutOfScope,
			OpenAssumptions: parsed.InferredAssumptions,
			ReplaceACs:      replaceACs,
			AddACs:          in.AddACs,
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

		e.emitRunSystemEvent(ctx, run.ID, latest.ID, map[string]any{
			"event":            "clarify_frozen",
			"nodeKey":          "clarify",
			"agreementVersion": task.AgreementVersion,
			"message":          fmt.Sprintf("产品需求已定稿冻结（口径 v%d）", task.AgreementVersion),
		})

		res := ConfirmStageResult{
			Task:          task,
			Run:           run,
			ConfirmedNode: "clarify",
		}

		// Optionally advance directly into technical plan if requested and repo is already bound.
		if in.AutoAdvance {
			if _, hasPlan := run.TemplateSnapshot.NodeByKey("plan"); hasPlan {
				if bindErr := e.ensureRunWorkspaceBound(ctx, &run, proj); bindErr == nil {
					res.NextStarted = true
					res.NextNodeKey = "plan"
					if in.Async {
						releaseLockOnReturn = false
						go func() {
							defer e.releaseRunLock(run.ID)
							defer func() {
								if r := recover(); r != nil {
									slog.Error("panic in clarify->plan autoAdvance", "runId", run.ID, "panic", r)
								}
							}()
							bgCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
							defer cancel()
							_, _ = e.executeNodeLocked(bgCtx, ExecuteNodeInput{
								RunID:       run.ID,
								NodeKey:     "plan",
								TriggeredBy: "edge",
								ModelAlias:  in.ModelAlias,
							})
						}()
					} else {
						planAtt, planErr := e.executeNodeLocked(ctx, ExecuteNodeInput{
							RunID:       run.ID,
							NodeKey:     "plan",
							TriggeredBy: "edge",
							ModelAlias:  in.ModelAlias,
						})
						if planErr != nil {
							return res, planErr
						}
						res.Attempt = &planAtt
					}
				}
			}
		}
		return res, nil
	}

	// nodeKey == "plan": approve technical plan WITHOUT bumping product AgreementVersion!
	if latest.AgreementVersion > 0 && latest.AgreementVersion < task.AgreementVersion {
		return ConfirmStageResult{}, fmt.Errorf("%w: 该技术方案基于旧产品口径 v%d（当前 v%d），请先基于最新需求重新生成方案", ErrStageConflict, latest.AgreementVersion, task.AgreementVersion)
	}
	if err := e.ensureRunWorkspaceBound(ctx, &run, proj); err != nil {
		return ConfirmStageResult{}, err
	}

	latest.Status = domain.NodeStatusSucceeded
	_ = e.store.UpdateNodeAttempt(ctx, *latest)
	if act, actErr := e.store.GetNodeActivation(ctx, latest.ActivationID); actErr == nil {
		act.Status = domain.NodeStatusSucceeded
		act.UpdatedAt = now
		_ = e.store.UpdateNodeActivation(ctx, act)
	}
	e.resolvePendingGatesForNode(ctx, run.ID, "plan", now)

	e.emitRunSystemEvent(ctx, run.ID, latest.ID, map[string]any{
		"event":   "plan_approved",
		"nodeKey": "plan",
		"message": "技术施工方案已批准，即将进入编码实现与确定性自检…",
	})

	deliveryPlan := AdvancePlan{
		TargetNodeKey:       "implement",
		RunDeliveryPipeline: true,
		PromptOverride:      in.PromptOverride,
		ModelAlias:          in.ModelAlias,
		UseWorktree:         in.UseWorktree,
	}

	res := ConfirmStageResult{
		Task:          task,
		Run:           run,
		ConfirmedNode: "plan",
		NextStarted:   true,
		NextNodeKey:   "implement",
	}

	if in.Async {
		releaseLockOnReturn = false
		go func() {
			defer e.releaseRunLock(run.ID)
			defer func() {
				if r := recover(); r != nil {
					slog.Error("panic in plan->implement confirm", "runId", run.ID, "panic", r)
				}
			}()
			bgCtx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
			defer cancel()
			if _, execErr := e.runDeliveryPipeline(bgCtx, run.ID, deliveryPlan); execErr != nil {
				slog.Warn("plan confirm delivery pipeline finished with error", "runId", run.ID, "err", execErr)
			}
		}()
		return res, nil
	}

	att, execErr := e.runDeliveryPipeline(ctx, run.ID, deliveryPlan)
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
	gates, err := e.store.ListHumanGatesByRun(ctx, runID)
	if err != nil {
		return
	}
	for _, g := range gates {
		if g.NodeKey == nodeKey && g.Status == domain.HumanGatePending {
			g.Status = domain.HumanGateResolved
			g.ResolvedAt = &now
			_ = e.store.UpdateHumanGate(ctx, g)
		}
	}
}

// upsertStageHumanGate maintains at most one pending HumanGate per (run, nodeKey),
// updating it in place across multi-turn refinements so stale duplicate cards never pile up.
func (e *Engine) upsertStageHumanGate(ctx context.Context, task domain.Task, run domain.Run, attempt domain.NodeAttempt, raw json.RawMessage) error {
	var parsed struct {
		AssistantReply string                    `json:"assistant_reply"`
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
	now := time.Now().UTC()

	// Cancel/supersede any older pending gate for the same nodeKey so only the latest draft card stays pending.
	if existing, err := e.store.ListHumanGatesByRun(ctx, run.ID); err == nil {
		for _, g := range existing {
			if g.NodeKey == attempt.NodeKey && g.Status == domain.HumanGatePending {
				g.Status = domain.HumanGateCancelled
				g.ResolvedAt = &now
				_ = e.store.UpdateHumanGate(ctx, g)
			}
		}
	}

	title := "产品需求草案 · 待确认或继续补充"
	if attempt.NodeKey == "plan" {
		title = "技术施工方案 · 待确认或继续调整"
	}
	gate := domain.HumanGate{
		ID:                uuid.NewString(),
		TaskID:            task.ID,
		RunID:             run.ID,
		NodeKey:           attempt.NodeKey,
		AttemptID:         attempt.ID,
		Title:             title,
		Summary:           summary,
		Questions:         parsed.Questions,
		Status:            domain.HumanGatePending,
		ResolvesAgreement: attempt.NodeKey == "clarify",
		CreatedAt:         now,
	}
	if err := e.store.CreateHumanGate(ctx, gate); err != nil {
		return err
	}
	return e.store.AppendBreakpointEvent(ctx, domain.BreakpointEvent{
		ID:        uuid.NewString(),
		TaskID:    task.ID,
		RunID:     run.ID,
		NodeKey:   attempt.NodeKey,
		Kind:      domain.BreakpointWaitingHuman,
		Summary:   fmt.Sprintf("阶段 %s 产出草案 v%d，等待继续对话或确认定稿", attempt.NodeKey, attempt.AttemptNumber),
		CreatedAt: now,
	})
}

func buildConversationContext(priorAttempts []domain.NodeAttempt, nodeKey string) string {
	if len(priorAttempts) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## 本阶段历史对话与上一版草案（你必须在上一版基础上增量修订，不要推翻已对齐内容）\n")
	for _, a := range priorAttempts {
		if strings.TrimSpace(a.PromptOverride) != "" {
			fmt.Fprintf(&b, "- [用户第 %d 轮补充] %s\n", a.AttemptNumber, strings.TrimSpace(a.PromptOverride))
		}
		if a.GatePayloadJSON != "" {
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
				fmt.Fprintf(&b, "- [AI 第 %d 轮回复] %s\n", a.AttemptNumber, reply)
			}
		}
	}
	last := priorAttempts[len(priorAttempts)-1]
	if last.GatePayloadJSON != "" {
		fmt.Fprintf(&b, "\n### 上一版完整 %s 草案 JSON（请在此基础上按用户最新消息精准更新）\n```json\n%s\n```\n", nodeKey, clipText(last.GatePayloadJSON, 6000))
	}
	return b.String()
}

// Re-export FormatSnapshotShort helper cleanly for internal callers.
var _ = runtime.FormatSnapshotShort
