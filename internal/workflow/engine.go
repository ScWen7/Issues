package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

// ErrStaleReceipt is returned when business acceptance is attempted against a stale or incomplete receipt.
var ErrStaleReceipt = errors.New("delivery receipt is stale or has unverified acceptance criteria")

// Engine orchestrates native Tasks, Runs, NodeActivations, NodeAttempts,
// HumanGates, DeliveryReceipts, AcceptanceDecisions, and evidence staleness.
type Engine struct {
	store     repo.Store
	executor  runtime.AgentExecutor
	knowledge *knowledge.Service
	aliases   runtime.AliasConfig
	hub       *EventHub
	eventSeq  atomic.Int64
}

// NewEngine wires the core workflow orchestration engine.
func NewEngine(
	store repo.Store,
	executor runtime.AgentExecutor,
	knowledgeSvc *knowledge.Service,
	aliases runtime.AliasConfig,
	hub *EventHub,
) *Engine {
	if hub == nil {
		hub = NewEventHub()
	}
	if executor == nil {
		executor = &runtime.MockExecutor{}
	}
	return &Engine{
		store:     store,
		executor:  executor,
		knowledge: knowledgeSvc,
		aliases:   aliases,
		hub:       hub,
	}
}

// Hub returns the streaming event hub for SSE subscribers.
func (e *Engine) Hub() *EventHub { return e.hub }

// Aliases returns the loaded global alias configuration.
func (e *Engine) Aliases() runtime.AliasConfig { return e.aliases }

// CreateTaskInput supports minimalist business-first task creation:
// only ProjectID + BusinessSymptom (Title auto-derived if empty) are needed; technical parameters inherit from Project.
type CreateTaskInput struct {
	ProjectID          string                       `json:"projectId"`
	Title              string                       `json:"title,omitempty"`
	BusinessSymptom    string                       `json:"businessSymptom"`
	InitialACs         []domain.AcceptanceCriterion `json:"initialAcs,omitempty"`
	ExternalRef        *domain.ExternalRef          `json:"externalRef,omitempty"`
	WorkflowTemplateID string                       `json:"workflowTemplateId,omitempty"`
	WorkspacePath      string                       `json:"workspacePath,omitempty"`
	WorktreeBranch     string                       `json:"worktreeBranch,omitempty"`
	HeadCommit         string                       `json:"headCommit,omitempty"`
	ClarifyModelAlias  string                       `json:"clarifyModelAlias,omitempty"`
	ModelOverrides     map[string]domain.ModelSpec  `json:"modelOverrides,omitempty"`
	AutoStart          bool                         `json:"autoStart,omitempty"`
}

// CreateTaskResult returns the newly created Task and its initial Run.
type CreateTaskResult struct {
	Task domain.Task `json:"task"`
	Run  domain.Run  `json:"run"`
}

// CreateTaskAndRun creates a Task and an initial Run inheriting defaults from Project.
func (e *Engine) CreateTaskAndRun(ctx context.Context, in CreateTaskInput) (CreateTaskResult, error) {
	if strings.TrimSpace(in.ProjectID) == "" {
		return CreateTaskResult{}, fmt.Errorf("projectId is required")
	}
	symptom := strings.TrimSpace(in.BusinessSymptom)
	title := strings.TrimSpace(in.Title)
	if title == "" {
		if symptom == "" {
			return CreateTaskResult{}, fmt.Errorf("title or businessSymptom is required")
		}
		title = deriveTitle(symptom)
	}

	proj, err := e.store.GetProject(ctx, in.ProjectID)
	if err != nil {
		return CreateTaskResult{}, fmt.Errorf("load project %q: %w", in.ProjectID, err)
	}

	tplID := in.WorkflowTemplateID
	if tplID == "" {
		tplID = proj.DefaultWorkflowID
	}
	if tplID == "" {
		tplID = domain.TemplateIDStandardDelivery
	}
	tpl, err := e.store.GetWorkflowTemplate(ctx, tplID)
	if err != nil {
		return CreateTaskResult{}, fmt.Errorf("load workflow template %q: %w", tplID, err)
	}

	workspacePath := in.WorkspacePath
	if workspacePath == "" {
		workspacePath = proj.RepoPath
	}

	now := time.Now().UTC()
	acs := make([]domain.AcceptanceCriterion, len(in.InitialACs))
	for i, ac := range in.InitialACs {
		if ac.ID == "" {
			ac.ID = fmt.Sprintf("AC-%d", i+1)
		}
		if ac.Source == "" {
			ac.Source = "original"
		}
		ac.AddedInVersion = 1
		ac.UpdatedInVersion = 1
		acs[i] = ac
	}

	task := domain.Task{
		ID:               uuid.NewString(),
		ProjectID:        proj.ID,
		Title:            title,
		BusinessSymptom:  symptom,
		AgreementVersion: 1,
		Agreement: domain.WorkAgreement{
			Version:   1,
			Summary:   symptom,
			ACs:       acs,
			UpdatedAt: now,
		},
		Status:      domain.TaskStatusDraft,
		ExternalRef: in.ExternalRef,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := e.store.CreateTask(ctx, task); err != nil {
		return CreateTaskResult{}, fmt.Errorf("create task: %w", err)
	}

	run := domain.Run{
		ID:                 uuid.NewString(),
		TaskID:             task.ID,
		ProjectID:          proj.ID,
		WorkflowTemplateID: tpl.ID,
		TemplateSnapshot:   tpl,
		WorkspacePath:      workspacePath,
		WorktreeBranch:     in.WorktreeBranch,
		BaseCommit:         in.HeadCommit,
		CurrentHeadCommit:  in.HeadCommit,
		ModelOverrides:     in.ModelOverrides,
		Status:             domain.RunStatusPending,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := e.store.CreateRun(ctx, run); err != nil {
		return CreateTaskResult{}, fmt.Errorf("create run: %w", err)
	}

	// Pre-create initial activation for the entry node.
	if len(tpl.Nodes) > 0 {
		entry := tpl.Nodes[0]
		act := domain.NodeActivation{
			ID:            uuid.NewString(),
			RunID:         run.ID,
			NodeKey:       entry.Key,
			BranchKey:     "main",
			WorkspacePath: workspacePath,
			Round:         1,
			Status:        domain.NodeStatusPending,
			TriggeredBy:   "initial",
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if err := e.store.CreateNodeActivation(ctx, act); err != nil {
			return CreateTaskResult{}, fmt.Errorf("create initial activation: %w", err)
		}
	}

	return CreateTaskResult{Task: task, Run: run}, nil
}

// ExecuteNodeInput controls execution of a single node activation/attempt.
type ExecuteNodeInput struct {
	RunID          string
	NodeKey        string
	BranchKey      string
	TriggeredBy    string
	ModelAlias     string
	ModelOverride  *domain.ModelSpec
	PromptOverride string
	HeadCommit     string
}

// ExecuteNode runs one node attempt, binding (Task.AgreementVersion, HeadCommit),
// performing forced knowledge pre-injection where applicable, streaming events, and handling Gate results.
func (e *Engine) ExecuteNode(ctx context.Context, in ExecuteNodeInput) (domain.NodeAttempt, error) {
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
	nodeSpec, ok := run.TemplateSnapshot.NodeByKey(in.NodeKey)
	if !ok {
		return domain.NodeAttempt{}, fmt.Errorf("node %q not found in workflow %q", in.NodeKey, run.WorkflowTemplateID)
	}

	branchKey := in.BranchKey
	if branchKey == "" {
		branchKey = "main"
	}
	triggeredBy := in.TriggeredBy
	if triggeredBy == "" {
		triggeredBy = "edge"
	}

	// Find or create NodeActivation.
	activations, err := e.store.ListNodeActivations(ctx, run.ID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	var act domain.NodeActivation
	round := 1
	foundPending := false
	for _, a := range activations {
		if a.NodeKey == in.NodeKey && a.BranchKey == branchKey {
			if a.Round >= round {
				round = a.Round + 1
			}
			if a.Status == domain.NodeStatusPending && triggeredBy == "initial" {
				act = a
				foundPending = true
			}
		}
	}
	now := time.Now().UTC()
	if !foundPending {
		act = domain.NodeActivation{
			ID:            uuid.NewString(),
			RunID:         run.ID,
			NodeKey:       in.NodeKey,
			BranchKey:     branchKey,
			WorkspacePath: run.WorkspacePath,
			Round:         round,
			Status:        domain.NodeStatusRunning,
			TriggeredBy:   triggeredBy,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if err := e.store.CreateNodeActivation(ctx, act); err != nil {
			return domain.NodeAttempt{}, err
		}
	} else {
		act.Status = domain.NodeStatusRunning
		act.UpdatedAt = now
		_ = e.store.UpdateNodeActivation(ctx, act)
	}

	// Count existing attempts for this activation.
	allAttempts, err := e.store.ListNodeAttempts(ctx, run.ID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	attemptNum := 1
	for _, a := range allAttempts {
		if a.ActivationID == act.ID && a.AttemptNumber >= attemptNum {
			attemptNum = a.AttemptNumber + 1
		}
	}

	headCommit := in.HeadCommit
	if headCommit == "" {
		headCommit = run.CurrentHeadCommit
	}
	if headCommit != "" && headCommit != run.CurrentHeadCommit {
		run.CurrentHeadCommit = headCommit
	}

	resolved, err := runtime.ResolveModel(runtime.ModelResolutionInput{
		AttemptOverrideSpec:  in.ModelOverride,
		AttemptOverrideAlias: in.ModelAlias,
		NodeAlias:            nodeSpec.ModelAlias,
		RunModelOverrides:    run.ModelOverrides,
		ProjectDefaultAlias:  proj.DefaultModelAlias,
		ProjectAliases:       proj.ModelAliases,
		Global:               e.aliases,
	})
	if err != nil {
		return domain.NodeAttempt{}, err
	}

	attempt := domain.NodeAttempt{
		ID:               uuid.NewString(),
		ActivationID:     act.ID,
		RunID:            run.ID,
		TaskID:           task.ID,
		NodeKey:          nodeSpec.Key,
		AttemptNumber:    attemptNum,
		AgreementVersion: task.AgreementVersion,
		HeadCommit:       headCommit,
		ModelAlias:       resolved.Alias,
		ResolvedProvider: resolved.Spec.Provider,
		ResolvedModel:    resolved.Spec.Model,
		PromptOverride:   in.PromptOverride,
		Status:           domain.NodeStatusRunning,
		GateTool:         nodeSpec.GateTool,
		StartedAt:        now,
	}
	if err := e.store.CreateNodeAttempt(ctx, attempt); err != nil {
		return domain.NodeAttempt{}, err
	}

	run.Status = domain.RunStatusRunning
	run.UpdatedAt = now
	if nodeSpec.Kind == "clarify" {
		task.Status = domain.TaskStatusClarifying
		task.UpdatedAt = now
		_ = e.store.UpdateTask(ctx, task)
	}
	_ = e.store.UpdateRun(ctx, run)

	emitSystem := func(attemptID string, payload map[string]any) {
		raw, _ := json.Marshal(payload)
		ev := domain.AttemptEvent{
			ID:          uuid.NewString(),
			AttemptID:   attemptID,
			RunID:       run.ID,
			Seq:         e.eventSeq.Add(1),
			Type:        domain.EventTypeSystem,
			PayloadJSON: string(raw),
			CreatedAt:   time.Now().UTC(),
		}
		_ = e.store.AppendAttemptEvent(ctx, ev)
		e.hub.Publish(ev)
	}

	// Triggered progressive knowledge recall on clarify & plan nodes (bounded budget; 0 hits -> silent).
	var injectedSection string
	if e.knowledge != nil && (nodeSpec.Kind == "clarify" || nodeSpec.Kind == "plan") {
		queryText := strings.TrimSpace(task.Title + "\n" + task.BusinessSymptom + "\n" + in.PromptOverride)
		bundle, err := e.knowledge.PrepareTriggeredInjection(ctx, knowledge.InjectionQuery{
			ProjectID: proj.ID,
			QueryText: queryText,
			TaskID:    task.ID,
			RunID:     run.ID,
			AttemptID: attempt.ID,
			NodeKey:   nodeSpec.Key,
		})
		if err == nil {
			injectedSection = bundle.PromptSection
			msg := "本轮未命中特定项目经验（已静音，未额外注入上下文）"
			if len(bundle.Receipt.InjectedItems) > 0 {
				msg = fmt.Sprintf("按触发条件命中并注入 %d 条相关经验（已写入 ContextReceipt）", len(bundle.Receipt.InjectedItems))
			}
			emitSystem(attempt.ID, map[string]any{
				"event":         "knowledge_injected",
				"nodeKey":       nodeSpec.Key,
				"injectedCount": len(bundle.Receipt.InjectedItems),
				"message":       msg,
			})
		}
	}

	prompt := buildNodePrompt(task, nodeSpec, injectedSection, in.PromptOverride)
	readOnly := nodeSpec.Kind == "clarify" || nodeSpec.Kind == "plan" || nodeSpec.Kind == "review" || nodeSpec.Kind == "distill"

	execRes, execErr := e.executor.Execute(ctx, runtime.ExecuteRequest{
		AttemptID:      attempt.ID,
		ProjectID:      proj.ID,
		WorkspacePath:  act.WorkspacePath,
		Model:          resolved.Spec,
		Prompt:         prompt,
		GateTool:       nodeSpec.GateTool,
		ReadOnly:       readOnly,
		MaxGateRetries: 2,
		OnEvent: func(se runtime.StreamEvent) {
			rawPayload, _ := json.Marshal(se.Payload)
			ev := domain.AttemptEvent{
				ID:          uuid.NewString(),
				AttemptID:   attempt.ID,
				RunID:       run.ID,
				Seq:         e.eventSeq.Add(1),
				Type:        se.Type,
				PayloadJSON: string(rawPayload),
				CreatedAt:   time.Now().UTC(),
			}
			_ = e.store.AppendAttemptEvent(ctx, ev)
			e.hub.Publish(ev)
		},
	})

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

	if execErr != nil {
		attempt.Status = domain.NodeStatusFailed
		attempt.ErrorMessage = execErr.Error()
		act.Status = domain.NodeStatusFailed
		run.Status = domain.RunStatusFailed
	} else if execRes.GateSubmission != nil {
		attempt.GateVerdict = execRes.GateSubmission.Verdict
		attempt.GatePayloadJSON = string(execRes.GateSubmission.Payload)
		if nodeSpec.Kind == "clarify" {
			applyClarifyPayloadToTask(&task, execRes.GateSubmission.Payload, finished)
		}
		switch execRes.GateSubmission.Verdict {
		case "need_human":
			attempt.Status = domain.NodeStatusWaitingHuman
			act.Status = domain.NodeStatusWaitingHuman
			run.Status = domain.RunStatusWaitingHuman
			task.Status = domain.TaskStatusWaitingHuman
			_ = e.createHumanGateFromPayload(ctx, task, run, attempt, execRes.GateSubmission.Payload)
		case "fail":
			attempt.Status = domain.NodeStatusFailed
			act.Status = domain.NodeStatusFailed
			run.Status = domain.RunStatusFailed
		default:
			attempt.Status = domain.NodeStatusSucceeded
			act.Status = domain.NodeStatusSucceeded
			if nodeSpec.Kind == "clarify" && hasQuestionsInPayload(execRes.GateSubmission.Payload) {
				attempt.Status = domain.NodeStatusWaitingHuman
				act.Status = domain.NodeStatusWaitingHuman
				run.Status = domain.RunStatusWaitingHuman
				task.Status = domain.TaskStatusWaitingHuman
				_ = e.createHumanGateFromPayload(ctx, task, run, attempt, execRes.GateSubmission.Payload)
			} else if nodeSpec.Kind == "clarify" {
				run.Status = domain.RunStatusPending
				task.Status = domain.TaskStatusPlanning
			} else if nodeSpec.Kind == "review" && execRes.GateSubmission.Verdict == "pass" {
				_ = e.publishDeliveryReceipt(ctx, proj, task, run, attempt, execRes.GateSubmission.Payload)
				run.Status = domain.RunStatusReadyForAccept
				task.Status = domain.TaskStatusAccept
				task.ReadyForAcceptAt = &finished
			}
		}
	} else {
		attempt.Status = domain.NodeStatusSucceeded
		act.Status = domain.NodeStatusSucceeded
	}

	act.UpdatedAt = finished
	run.UpdatedAt = finished
	task.UpdatedAt = finished
	_ = e.store.UpdateNodeAttempt(ctx, attempt)
	_ = e.store.UpdateNodeActivation(ctx, act)
	_ = e.store.UpdateRun(ctx, run)
	_ = e.store.UpdateTask(ctx, task)

	emitSystem(attempt.ID, map[string]any{
		"event":       "attempt_finished",
		"nodeKey":     attempt.NodeKey,
		"attemptId":   attempt.ID,
		"status":      attempt.Status,
		"gateVerdict": attempt.GateVerdict,
		"durationMs":  attempt.DurationMS,
		"error":       attempt.ErrorMessage,
		"message":     fmt.Sprintf("节点 %s 执行结束：status=%s verdict=%s duration=%dms", attempt.NodeKey, attempt.Status, attempt.GateVerdict, attempt.DurationMS),
	})

	return attempt, execErr
}

// StartNodeAsync launches ExecuteNode in a background goroutine with timeout and panic protection.
func (e *Engine) StartNodeAsync(in ExecuteNodeInput) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("panic in StartNodeAsync", "runId", in.RunID, "nodeKey", in.NodeKey, "panic", r)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
		defer cancel()
		if _, err := e.ExecuteNode(ctx, in); err != nil {
			slog.Warn("async node execution finished with error", "runId", in.RunID, "nodeKey", in.NodeKey, "err", err)
		}
	}()
}

// StartRetryAsync launches RetryNode in a background goroutine with timeout and panic protection.
func (e *Engine) StartRetryAsync(in RetryNodeInput) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("panic in StartRetryAsync", "runId", in.RunID, "nodeKey", in.NodeKey, "panic", r)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
		defer cancel()
		if _, err := e.RetryNode(ctx, in); err != nil {
			slog.Warn("async node retry finished with error", "runId", in.RunID, "nodeKey", in.NodeKey, "err", err)
		}
	}()
}

// RetryMode determines whether retry affects only the target node or replays downstream.
type RetryMode string

const (
	RetryModeSingle     RetryMode = "retry_single"
	RetryModeReplayFrom RetryMode = "replay_from"
)

// RetryNodeInput specifies single-node flexible retry or cascade replay parameters.
type RetryNodeInput struct {
	RunID          string            `json:"runId"`
	NodeKey        string            `json:"nodeKey"`
	Mode           RetryMode         `json:"mode"` // retry_single | replay_from
	ModelAlias     string            `json:"modelAlias,omitempty"`
	ModelOverride  *domain.ModelSpec `json:"modelOverride,omitempty"`
	PromptOverride string            `json:"promptOverride,omitempty"`
	NewHeadCommit  string            `json:"newHeadCommit,omitempty"`
	Async          bool              `json:"async,omitempty"`
}

// RetryNode executes a target node again while keeping all historical attempts intact.
// When headCommit changes or replay_from is requested, downstream attempts and prior receipts
// are preserved for inspection and marked stale.
func (e *Engine) RetryNode(ctx context.Context, in RetryNodeInput) (domain.NodeAttempt, error) {
	run, err := e.store.GetRun(ctx, in.RunID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	mode := in.Mode
	if mode == "" {
		mode = RetryModeSingle
	}
	downstream := run.TemplateSnapshot.DownstreamKeys(in.NodeKey)

	if in.NewHeadCommit != "" && in.NewHeadCommit != run.CurrentHeadCommit {
		run.CurrentHeadCommit = in.NewHeadCommit
		run.UpdatedAt = time.Now().UTC()
		if err := e.store.UpdateRun(ctx, run); err != nil {
			return domain.NodeAttempt{}, err
		}
		task, err := e.store.GetTask(ctx, run.TaskID)
		if err == nil {
			reason := fmt.Sprintf("代码提交已推进至 %s，旧证据需补齐后才可验收", shortCommit(in.NewHeadCommit))
			_ = e.store.MarkAttemptsStale(ctx, run.ID, downstream, reason)
			_ = e.store.MarkDeliveryReceiptsStale(ctx, task.ID, task.AgreementVersion, in.NewHeadCommit, reason)
		}
	} else if mode == RetryModeReplayFrom && len(downstream) > 0 {
		reason := fmt.Sprintf("上游节点 %s 已触发级联重跑（replay_from）", in.NodeKey)
		_ = e.store.MarkAttemptsStale(ctx, run.ID, downstream, reason)
	}

	return e.ExecuteNode(ctx, ExecuteNodeInput{
		RunID:          in.RunID,
		NodeKey:        in.NodeKey,
		TriggeredBy:    string(mode),
		ModelAlias:     in.ModelAlias,
		ModelOverride:  in.ModelOverride,
		PromptOverride: in.PromptOverride,
		HeadCommit:     in.NewHeadCommit,
	})
}

// UpdateAgreementInput modifies a Task's frozen WorkAgreement, bumping agreementVersion
// and automatically marking prior attempts and DeliveryReceipts as stale.
type UpdateAgreementInput struct {
	TaskID             string                       `json:"taskId"`
	Summary            string                       `json:"summary,omitempty"`
	AddACs             []domain.AcceptanceCriterion `json:"addAcs,omitempty"`
	ReplaceACs         []domain.AcceptanceCriterion `json:"replaceAcs,omitempty"`
	ConfirmAllACs      bool                         `json:"confirmAllAcs,omitempty"`
	ConfirmOriginalACs bool                         `json:"confirmOriginalAcs,omitempty"`
	ConfirmedACIDs     []string                     `json:"confirmedAcIds,omitempty"`
	AddDecisions       []domain.DecisionRecord      `json:"addDecisions,omitempty"`
	Scope              []string                     `json:"scope,omitempty"`
	OutOfScope         []string                     `json:"outOfScope,omitempty"`
	UpstreamSamples    []string                     `json:"upstreamSamples,omitempty"`
	SourceNodeKey      string                       `json:"-"`
	SourceAttemptID    string                       `json:"-"`
}

// UpdateAgreement bumps Task.AgreementVersion and marks stale attempts & delivery receipts
// so outdated evidence can never silently pass business acceptance.
func (e *Engine) UpdateAgreement(ctx context.Context, in UpdateAgreementInput) (domain.Task, error) {
	task, err := e.store.GetTask(ctx, in.TaskID)
	if err != nil {
		return domain.Task{}, err
	}
	now := time.Now().UTC()
	nextVersion := task.AgreementVersion + 1
	task.AgreementVersion = nextVersion
	task.Agreement.Version = nextVersion
	task.Agreement.UpdatedAt = now
	if in.Summary != "" {
		task.Agreement.Summary = in.Summary
	}
	if len(in.Scope) > 0 {
		task.Agreement.Scope = in.Scope
	}
	if len(in.OutOfScope) > 0 {
		task.Agreement.OutOfScope = in.OutOfScope
	}
	if len(in.UpstreamSamples) > 0 {
		task.Agreement.UpstreamSamples = in.UpstreamSamples
	}
	if len(in.ReplaceACs) > 0 {
		task.Agreement.ACs = make([]domain.AcceptanceCriterion, len(in.ReplaceACs))
		for i, ac := range in.ReplaceACs {
			if ac.ID == "" {
				ac.ID = fmt.Sprintf("AC-%d", i+1)
			}
			if ac.AddedInVersion == 0 {
				ac.AddedInVersion = nextVersion
			}
			ac.UpdatedInVersion = nextVersion
			task.Agreement.ACs[i] = ac
		}
	}
	if in.ConfirmAllACs {
		for i := range task.Agreement.ACs {
			task.Agreement.ACs[i].Confirmed = true
			task.Agreement.ACs[i].UpdatedInVersion = nextVersion
		}
	} else if len(in.ConfirmedACIDs) > 0 {
		confirmedSet := make(map[string]bool, len(in.ConfirmedACIDs))
		for _, id := range in.ConfirmedACIDs {
			confirmedSet[id] = true
		}
		for i := range task.Agreement.ACs {
			if confirmedSet[task.Agreement.ACs[i].ID] {
				task.Agreement.ACs[i].Confirmed = true
				task.Agreement.ACs[i].UpdatedInVersion = nextVersion
			}
		}
	} else if in.ConfirmOriginalACs {
		for i := range task.Agreement.ACs {
			if task.Agreement.ACs[i].Source != "inferred" {
				task.Agreement.ACs[i].Confirmed = true
				task.Agreement.ACs[i].UpdatedInVersion = nextVersion
			}
		}
	}
	for _, ac := range in.AddACs {
		if ac.ID == "" {
			ac.ID = fmt.Sprintf("AC-%d", len(task.Agreement.ACs)+1)
		}
		if ac.Source == "" {
			ac.Source = "decision"
		}
		ac.Confirmed = true
		ac.AddedInVersion = nextVersion
		ac.UpdatedInVersion = nextVersion
		task.Agreement.ACs = append(task.Agreement.ACs, ac)
	}
	if len(in.AddDecisions) > 0 {
		task.Agreement.Decisions = append(task.Agreement.Decisions, in.AddDecisions...)
	}
	task.UpdatedAt = now
	if err := e.store.UpdateTask(ctx, task); err != nil {
		return domain.Task{}, err
	}

	reason := fmt.Sprintf("工作约定已升级至 v%d，旧口径证据已标记为 stale", nextVersion)
	runs, _ := e.store.ListRunsByTask(ctx, task.ID)
	headCommit := ""
	invalidated := false

	if in.SourceNodeKey == "" {
		for _, r := range runs {
			if headCommit == "" {
				headCommit = r.CurrentHeadCommit
			}
			_ = e.store.MarkAttemptsStale(ctx, r.ID, nil, reason)
		}
		_ = e.store.MarkDeliveryReceiptsStale(ctx, task.ID, nextVersion, headCommit, reason)
		invalidated = true
	} else {
		for _, r := range runs {
			if headCommit == "" {
				headCommit = r.CurrentHeadCommit
			}
			attempts, listErr := e.store.ListNodeAttempts(ctx, r.ID)
			if listErr != nil {
				continue
			}
			for _, att := range attempts {
				if att.ID != in.SourceAttemptID && !att.Stale && att.AgreementVersion < nextVersion {
					att.Stale = true
					att.StaleReason = reason
					if err := e.store.UpdateNodeAttempt(ctx, att); err == nil {
						invalidated = true
					}
				}
			}
		}
		if receipts, listErr := e.store.ListDeliveryReceiptsByTask(ctx, task.ID); listErr == nil {
			for _, rc := range receipts {
				if !rc.Stale {
					if st, _ := rc.EvaluateStale(nextVersion, headCommit); st {
						invalidated = true
						break
					}
				}
			}
		}
		_ = e.store.MarkDeliveryReceiptsStale(ctx, task.ID, nextVersion, headCommit, reason)
	}

	if invalidated {
		_ = e.store.AppendBreakpointEvent(ctx, domain.BreakpointEvent{
			ID:        uuid.NewString(),
			TaskID:    task.ID,
			Kind:      domain.BreakpointStaleEvidence,
			Summary:   fmt.Sprintf("工作约定升级至 v%d，旧证据自动标灰（stale）", nextVersion),
			Detail:    reason,
			CreatedAt: now,
		})
	}

	return task, nil
}

// ResolveHumanGateInput submits human answers to a pending DecisionCard.
type ResolveHumanGateInput struct {
	GateID         string                       `json:"gateId"`
	Answers        map[string]string            `json:"answers"`
	AddACs         []domain.AcceptanceCriterion `json:"addAcs,omitempty"`
	ConfirmedACIDs []string                     `json:"confirmedAcIds,omitempty"`
}

// ResolveHumanGate records human answers, freezes them into Task.Agreement (bumping AgreementVersion),
// and wakes the paused Run.
func (e *Engine) ResolveHumanGate(ctx context.Context, in ResolveHumanGateInput) (domain.HumanGate, error) {
	gate, err := e.store.GetHumanGate(ctx, in.GateID)
	if err != nil {
		return domain.HumanGate{}, err
	}
	if gate.Status != domain.HumanGatePending {
		return gate, fmt.Errorf("human gate %s is already %s", gate.ID, gate.Status)
	}
	now := time.Now().UTC()
	var decisions []domain.DecisionRecord
	for i := range gate.Questions {
		q := &gate.Questions[i]
		if ans, ok := in.Answers[q.ID]; ok {
			q.Answer = strings.TrimSpace(ans)
		}
		if q.Required && strings.TrimSpace(q.Answer) == "" {
			return gate, fmt.Errorf("required question %q must be answered", q.ID)
		}
		if q.Answer != "" {
			decisions = append(decisions, domain.DecisionRecord{
				GateID:     gate.ID,
				QuestionID: q.ID,
				Prompt:     q.Prompt,
				Answer:     q.Answer,
				DecidedAt:  now,
			})
		}
	}
	gate.Status = domain.HumanGateResolved
	gate.ResolvedAt = &now
	if err := e.store.UpdateHumanGate(ctx, gate); err != nil {
		return domain.HumanGate{}, err
	}

	var newAgreementVersion int
	if gate.ResolvesAgreement || len(in.AddACs) > 0 || len(decisions) > 0 || len(in.ConfirmedACIDs) > 0 {
		updatedTask, err := e.UpdateAgreement(ctx, UpdateAgreementInput{
			TaskID:             gate.TaskID,
			AddACs:             in.AddACs,
			AddDecisions:       decisions,
			ConfirmedACIDs:     in.ConfirmedACIDs,
			ConfirmOriginalACs: len(in.ConfirmedACIDs) == 0,
			SourceNodeKey:      gate.NodeKey,
			SourceAttemptID:    gate.AttemptID,
		})
		if err != nil {
			return domain.HumanGate{}, err
		}
		newAgreementVersion = updatedTask.AgreementVersion
		updatedTask.Status = domain.TaskStatusPlanning
		updatedTask.UpdatedAt = now
		_ = e.store.UpdateTask(ctx, updatedTask)
	}

	if run, err := e.store.GetRun(ctx, gate.RunID); err == nil {
		run.Status = domain.RunStatusPending
		run.UpdatedAt = now
		_ = e.store.UpdateRun(ctx, run)
		if gate.AttemptID != "" {
			if att, attErr := e.store.GetNodeAttempt(ctx, gate.AttemptID); attErr == nil {
				att.Status = domain.NodeStatusSucceeded
				if newAgreementVersion > 0 {
					att.AgreementVersion = newAgreementVersion
				}
				att.Stale = false
				att.StaleReason = ""
				_ = e.store.UpdateNodeAttempt(ctx, att)
				if act, actErr := e.store.GetNodeActivation(ctx, att.ActivationID); actErr == nil {
					act.Status = domain.NodeStatusSucceeded
					act.UpdatedAt = now
					_ = e.store.UpdateNodeActivation(ctx, act)
				}
			}
		}
		raw, _ := json.Marshal(map[string]any{
			"event":   "human_gate_resolved",
			"gateId":  gate.ID,
			"nodeKey": gate.NodeKey,
			"message": fmt.Sprintf("人工拍板已提交并冻结工作约定（%d 项决定）", len(decisions)),
		})
		ev := domain.AttemptEvent{
			ID:          uuid.NewString(),
			AttemptID:   gate.AttemptID,
			RunID:       gate.RunID,
			Seq:         e.eventSeq.Add(1),
			Type:        domain.EventTypeSystem,
			PayloadJSON: string(raw),
			CreatedAt:   now,
		}
		if gate.AttemptID != "" {
			_ = e.store.AppendAttemptEvent(ctx, ev)
		}
		e.hub.Publish(ev)
	}
	return gate, nil
}

// DecideAcceptanceInput records an explicit business acceptance or rejection with reason.
type DecideAcceptanceInput struct {
	TaskID            string                   `json:"taskId"`
	DeliveryReceiptID string                   `json:"deliveryReceiptId"`
	Outcome           domain.AcceptanceOutcome `json:"outcome"` // accepted | rejected
	Reason            string                   `json:"reason,omitempty"`
	TargetReworkNode  string                   `json:"targetReworkNode,omitempty"`
	DecidedBy         string                   `json:"decidedBy,omitempty"`
}

// DecideAcceptance enforces evidence freshness (no stale acceptance!) and completes or routes rework.
func (e *Engine) DecideAcceptance(ctx context.Context, in DecideAcceptanceInput) (domain.AcceptanceDecision, error) {
	task, err := e.store.GetTask(ctx, in.TaskID)
	if err != nil {
		return domain.AcceptanceDecision{}, err
	}
	receipt, err := e.store.GetDeliveryReceipt(ctx, in.DeliveryReceiptID)
	if err != nil {
		return domain.AcceptanceDecision{}, err
	}
	if receipt.TaskID != task.ID {
		return domain.AcceptanceDecision{}, fmt.Errorf("delivery receipt %s does not belong to task %s", receipt.ID, task.ID)
	}
	run, err := e.store.GetRun(ctx, receipt.RunID)
	if err != nil {
		return domain.AcceptanceDecision{}, err
	}

	now := time.Now().UTC()
	if in.Outcome == domain.AcceptanceOutcomeAccepted {
		if ok, reason := receipt.CanAccept(task, run.CurrentHeadCommit); !ok {
			return domain.AcceptanceDecision{}, fmt.Errorf("%w: %s", ErrStaleReceipt, reason)
		}
		decision := domain.AcceptanceDecision{
			ID:                uuid.NewString(),
			TaskID:            task.ID,
			RunID:             run.ID,
			DeliveryReceiptID: receipt.ID,
			AgreementVersion:  task.AgreementVersion,
			HeadCommit:        run.CurrentHeadCommit,
			Outcome:           domain.AcceptanceOutcomeAccepted,
			Reason:            in.Reason,
			DecidedBy:         in.DecidedBy,
			CreatedAt:         now,
		}
		if err := e.store.CreateAcceptanceDecision(ctx, decision); err != nil {
			return domain.AcceptanceDecision{}, err
		}
		task.Status = domain.TaskStatusAccepted
		task.AcceptedAt = &now
		task.UpdatedAt = now
		_ = e.store.UpdateTask(ctx, task)

		run.Status = domain.RunStatusCompleted
		run.CompletedAt = &now
		run.UpdatedAt = now
		_ = e.store.UpdateRun(ctx, run)
		return decision, nil
	}

	if in.Outcome == domain.AcceptanceOutcomeRejected {
		if strings.TrimSpace(in.Reason) == "" {
			return domain.AcceptanceDecision{}, fmt.Errorf("rejection reason is required")
		}
		targetNode := in.TargetReworkNode
		if targetNode == "" {
			targetNode = "implement"
		}
		decision := domain.AcceptanceDecision{
			ID:                uuid.NewString(),
			TaskID:            task.ID,
			RunID:             run.ID,
			DeliveryReceiptID: receipt.ID,
			AgreementVersion:  task.AgreementVersion,
			HeadCommit:        run.CurrentHeadCommit,
			Outcome:           domain.AcceptanceOutcomeRejected,
			Reason:            strings.TrimSpace(in.Reason),
			TargetReworkNode:  targetNode,
			DecidedBy:         in.DecidedBy,
			CreatedAt:         now,
		}
		if err := e.store.CreateAcceptanceDecision(ctx, decision); err != nil {
			return domain.AcceptanceDecision{}, err
		}

		task.Status = domain.TaskStatusRejected
		task.UpdatedAt = now
		_ = e.store.UpdateTask(ctx, task)

		run.Status = domain.RunStatusRunning
		run.UpdatedAt = now
		_ = e.store.UpdateRun(ctx, run)

		// Queue a rework activation on targetNode.
		_ = e.store.CreateNodeActivation(ctx, domain.NodeActivation{
			ID:            uuid.NewString(),
			RunID:         run.ID,
			NodeKey:       targetNode,
			BranchKey:     "main",
			WorkspacePath: run.WorkspacePath,
			Round:         2,
			Status:        domain.NodeStatusPending,
			TriggeredBy:   "acceptance_reject",
			CreatedAt:     now,
			UpdatedAt:     now,
		})

		_ = e.store.AppendBreakpointEvent(ctx, domain.BreakpointEvent{
			ID:        uuid.NewString(),
			TaskID:    task.ID,
			RunID:     run.ID,
			NodeKey:   targetNode,
			Kind:      domain.BreakpointAcceptanceReject,
			Summary:   fmt.Sprintf("业务验收退回至 %s", targetNode),
			Detail:    decision.Reason,
			CreatedAt: now,
		})
		return decision, nil
	}

	return domain.AcceptanceDecision{}, fmt.Errorf("invalid acceptance outcome %q", in.Outcome)
}

func (e *Engine) createHumanGateFromPayload(ctx context.Context, task domain.Task, run domain.Run, attempt domain.NodeAttempt, raw json.RawMessage) error {
	var parsed struct {
		Restatement string                    `json:"restatement"`
		Summary     string                    `json:"summary"`
		Questions   []domain.DecisionQuestion `json:"questions"`
	}
	_ = json.Unmarshal(raw, &parsed)
	summary := parsed.Restatement
	if summary == "" {
		summary = parsed.Summary
	}
	now := time.Now().UTC()
	gate := domain.HumanGate{
		ID:                uuid.NewString(),
		TaskID:            task.ID,
		RunID:             run.ID,
		NodeKey:           attempt.NodeKey,
		AttemptID:         attempt.ID,
		Title:             fmt.Sprintf("[%s] 待确认决策", attempt.NodeKey),
		Summary:           summary,
		Questions:         parsed.Questions,
		Status:            domain.HumanGatePending,
		ResolvesAgreement: attempt.NodeKey == "clarify" || attempt.NodeKey == "plan",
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
		Summary:   fmt.Sprintf("节点 %s 暂停等待人类拍板（%d 项待确认）", attempt.NodeKey, len(parsed.Questions)),
		CreatedAt: now,
	})
}

func (e *Engine) publishDeliveryReceipt(ctx context.Context, proj domain.Project, task domain.Task, run domain.Run, attempt domain.NodeAttempt, raw json.RawMessage) error {
	var parsed struct {
		ReviewSummary      string                        `json:"review_summary"`
		VerifiableVersion  string                        `json:"verifiable_version"`
		ExperienceEntry    string                        `json:"experience_entry"`
		ACCoverage         []domain.ACVerificationItem   `json:"ac_coverage"`
		SecurityChecks     []domain.SecurityRedlineCheck `json:"security_checks"`
		FoundButUntouched  []string                      `json:"found_but_untouched"`
		ManualConfirmItems []string                      `json:"manual_confirm_items"`
	}
	_ = json.Unmarshal(raw, &parsed)

	verifiable := parsed.VerifiableVersion
	if verifiable == "" {
		verifiable = strings.TrimSpace(run.WorktreeBranch + " " + shortCommit(attempt.HeadCommit))
	}
	expEntry := parsed.ExperienceEntry
	if expEntry == "" {
		expEntry = proj.PreviewURLTemplate
	}

	// Ensure every current AC appears in coverage; missing ones become pending_verification.
	byID := make(map[string]domain.ACVerificationItem, len(parsed.ACCoverage))
	for _, c := range parsed.ACCoverage {
		if c.VerifiedInVersion == 0 && c.Status == domain.ACStatusVerified {
			c.VerifiedInVersion = task.AgreementVersion
		}
		byID[c.ACID] = c
	}
	coverage := make([]domain.ACVerificationItem, 0, len(task.Agreement.ACs))
	for _, ac := range task.Agreement.ACs {
		if item, ok := byID[ac.ID]; ok {
			if item.Text == "" {
				item.Text = ac.Text
			}
			coverage = append(coverage, item)
		} else {
			coverage = append(coverage, domain.ACVerificationItem{
				ACID:   ac.ID,
				Text:   ac.Text,
				Status: domain.ACStatusPendingVerification,
			})
		}
	}
	if len(coverage) == 0 && len(parsed.ACCoverage) > 0 {
		coverage = parsed.ACCoverage
	}

	receipt := domain.DeliveryReceipt{
		ID:                 uuid.NewString(),
		TaskID:             task.ID,
		RunID:              run.ID,
		AttemptID:          attempt.ID,
		AgreementVersion:   task.AgreementVersion,
		HeadCommit:         attempt.HeadCommit,
		VerifiableVersion:  verifiable,
		ExperienceEntry:    expEntry,
		ReviewSummary:      parsed.ReviewSummary,
		CheckerPassed:      true,
		ACCoverage:         coverage,
		SecurityChecks:     parsed.SecurityChecks,
		FoundButUntouched:  parsed.FoundButUntouched,
		ManualConfirmItems: parsed.ManualConfirmItems,
		CreatedAt:          time.Now().UTC(),
	}
	return e.store.CreateDeliveryReceipt(ctx, receipt)
}

func buildNodePrompt(task domain.Task, node domain.WorkflowNodeSpec, knowledgeSection, override string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# 任务：%s（当前工作约定口径 v%d）\n\n", task.Title, task.AgreementVersion)
	if task.BusinessSymptom != "" {
		fmt.Fprintf(&b, "## 业务现象 / 需求描述\n%s\n\n", task.BusinessSymptom)
	}
	if len(task.Agreement.ACs) > 0 {
		b.WriteString("## 当前工作约定 AC 列表（含历史冻结项）\n")
		for _, ac := range task.Agreement.ACs {
			confirmed := "待确认"
			if ac.Confirmed {
				confirmed = "已确认"
			}
			fmt.Fprintf(&b, "- [%s] %s（来源=%s，状态=%s，版本=v%d）\n", ac.ID, ac.Text, ac.Source, confirmed, ac.UpdatedInVersion)
		}
		b.WriteString("\n")
	}
	if len(task.Agreement.Decisions) > 0 {
		b.WriteString("## 已拍板的人类决定（本轮必须遵守，不再重复追问已拍板项）\n")
		for _, d := range task.Agreement.Decisions {
			fmt.Fprintf(&b, "- %s → **%s**\n", d.Prompt, d.Answer)
		}
		b.WriteString("\n")
	}
	if knowledgeSection != "" {
		b.WriteString(knowledgeSection)
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "## 当前节点：%s（%s）\n", node.Name, node.Key)
	if node.Kind == "clarify" {
		b.WriteString(`
### 本节点执行纪律（只读需求澄清）
1. **严格只读**：本节点严禁修改、新建或删除工作目录中的任何文件；仅按需快速查看少量关键目录或文件核对现状，不做全仓地毯式扫描。
2. **按需查阅项目经验**：若上方命中了相关项目经验，请优先核对；如需查阅更多历史经验，可按需调用内置 ` + "`search_knowledge`" + ` / ` + "`read_knowledge`" + ` 工具；若发现某条经验过时或与代码冲突，请在 knowledge_feedback 中上报。
3. **口径草案优先、区分「业务决策」与「客观事实」**：
   - restatement：用清晰大白话复述核心目标与范围；
   - acs：给出简洁、可验证的验收标准草案，严格区分原文依据（source="original"）与你的推断待确认项（source="inferred"）；
   - inferred_assumptions & upstream_samples：显式列出待确认假设，以及仍缺失的客观材料（如真实报文、错误现场、目标配置等）；
   - questions：**不要为了凑数提问**。如果需求已经足够清晰，questions 可以为空数组 [] 并直接设置 verdict="pass"；仅当存在真正影响业务后果的取舍时提出 1-3 个问题（仅在选项有限互斥时用 kind="choice"，否则用 kind="open"）；若缺失客观事实/样例，请用 kind="open" 索取脱敏材料，不要逼迫业务方用选择题盲猜事实。
4. **必须调用内置 Gate 工具**：请务必调用内置 MCP 工具 ` + "`submit_clarify_result`" + ` 提交结构化结果（若存在需要人确认或补充材料的问题，verdict 设为 "need_human"；若无须追问则设为 "pass"），切勿仅以纯文本结束。
`)
	} else if node.GateTool != "" {
		fmt.Fprintf(&b, "完成后必须调用内置 Gate MCP 工具 `%s` 提交结构化结果。\n", node.GateTool)
	}
	if override != "" {
		fmt.Fprintf(&b, "\n## 本轮人工补充指令 / 变更说明（最高优先级）\n%s\n", override)
	}
	return b.String()
}

func applyClarifyPayloadToTask(task *domain.Task, raw json.RawMessage, now time.Time) {
	var parsed struct {
		Restatement         string                       `json:"restatement"`
		ACs                 []domain.AcceptanceCriterion `json:"acs"`
		InferredAssumptions []string                     `json:"inferred_assumptions"`
		UpstreamSamples     []string                     `json:"upstream_samples"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return
	}
	if strings.TrimSpace(parsed.Restatement) != "" {
		task.Agreement.Summary = strings.TrimSpace(parsed.Restatement)
	}
	if len(parsed.ACs) > 0 {
		existingConfirmed := make(map[string]domain.AcceptanceCriterion)
		for _, ac := range task.Agreement.ACs {
			if ac.Confirmed {
				existingConfirmed[ac.ID] = ac
			}
		}
		merged := make([]domain.AcceptanceCriterion, 0, len(parsed.ACs))
		for i, ac := range parsed.ACs {
			if ac.ID == "" {
				ac.ID = fmt.Sprintf("AC-%d", i+1)
			}
			if ac.Source == "" {
				ac.Source = "original"
			}
			if prev, ok := existingConfirmed[ac.ID]; ok {
				ac.Confirmed = true
				ac.AddedInVersion = prev.AddedInVersion
			} else {
				ac.AddedInVersion = task.AgreementVersion
			}
			ac.UpdatedInVersion = task.AgreementVersion
			merged = append(merged, ac)
		}
		task.Agreement.ACs = merged
	}
	if len(parsed.InferredAssumptions) > 0 {
		task.Agreement.OpenAssumptions = parsed.InferredAssumptions
	}
	if len(parsed.UpstreamSamples) > 0 {
		task.Agreement.UpstreamSamples = parsed.UpstreamSamples
	}
	task.Agreement.UpdatedAt = now
}

func hasQuestionsInPayload(raw json.RawMessage) bool {
	var parsed struct {
		Questions []domain.DecisionQuestion `json:"questions"`
	}
	_ = json.Unmarshal(raw, &parsed)
	return len(parsed.Questions) > 0
}

func deriveTitle(symptom string) string {
	line := strings.Split(strings.TrimSpace(symptom), "\n")[0]
	runes := []rune(strings.TrimSpace(line))
	if len(runes) > 36 {
		return string(runes[:36]) + "…"
	}
	return string(runes)
}

func shortCommit(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}
