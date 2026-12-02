package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/checker"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/harness"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/runner"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

// ErrStaleReceipt is returned when business acceptance is attempted against a stale or incomplete receipt.
var ErrStaleReceipt = errors.New("delivery receipt is stale or has unverified acceptance criteria")

var (
	ErrEngineShuttingDown = errors.New("服务正在重启或关闭，请稍后重试")
	errManualStop         = errors.New("manual stop requested")
	errSwitchToWorktree   = errors.New("switch queued run to worktree")
	errServerShutdown     = errors.New("server shutdown")
)

const defaultRunSafetyTimeout = 6 * time.Hour

func newRunContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelCauseFunc) {
	ctx, cancelCause := context.WithCancelCause(context.WithoutCancel(parent))
	if timeout <= 0 {
		return ctx, cancelCause
	}
	ctx, cancelTimeout := context.WithTimeout(ctx, timeout)
	return ctx, func(cause error) {
		cancelCause(cause)
		cancelTimeout()
	}
}

func cancelReasonMessage(ctx context.Context, err error, kind string) string {
	if errors.Is(context.Cause(ctx), errSwitchToWorktree) {
		return "已退出本地目录执行，切换为独立 Git Worktree"
	}
	if errors.Is(context.Cause(ctx), errServerShutdown) || errors.Is(err, errServerShutdown) {
		switch kind {
		case "check":
			return "服务重启中断了当前检查，可直接重试继续"
		case "distill":
			return "服务重启中断了知识沉淀，可直接重试继续"
		default:
			return "服务重启中断了当前执行，可直接重试继续"
		}
	}
	switch kind {
	case "check":
		return "已手动停止当前检查"
	case "distill":
		return "已手动停止知识沉淀"
	default:
		return "已手动停止当前执行"
	}
}

// Engine orchestrates native Tasks, Runs, NodeActivations, NodeAttempts,
// HumanGates, DeliveryReceipts, AcceptanceDecisions, and evidence staleness.
type Engine struct {
	store                 repo.Store
	executor              runtime.AgentExecutor
	stageExecutor         StageExecutor
	knowledge             *knowledge.Service
	harness               *harness.Service
	aliases               runtime.AliasConfig
	hub                   *EventHub
	runnerHub             *runner.Hub
	eventMu               sync.Mutex
	mu                    sync.Mutex
	shuttingDown          bool
	activeRuns            map[string]context.Context
	workspaceLocker       *WorkspaceLocker
	activeStageInputs     map[string]RunStageInput
	activeCancels         map[string]context.CancelCauseFunc
	activeRunDone         map[string]chan struct{}
	WorktreeRoot          string // optional override for isolated git worktree root
	OnEntityChanged       func(entityType, id, projectID, action string)
	dagStepRetries        map[string]*dagStepRetries
	OnNotificationCreated func(n domain.Notification)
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
	e := &Engine{
		store:             store,
		executor:          executor,
		knowledge:         knowledgeSvc,
		harness:           harness.NewService(store),
		aliases:           aliases,
		hub:               hub,
		activeRuns:        make(map[string]context.Context),
		workspaceLocker:   &WorkspaceLocker{},
		activeStageInputs: make(map[string]RunStageInput),
		activeCancels:     make(map[string]context.CancelCauseFunc),
		activeRunDone:     make(map[string]chan struct{}),
	}
	e.stageExecutor = &DefaultSOPExecutor{engine: e}
	return e
}

// StopRun cancels an actively running async execution for runID, or reconciles orphaned running state.
func (e *Engine) StopRun(runID string) bool {
	e.mu.Lock()
	cancel, ok := e.activeCancels[runID]
	_, isActive := e.activeRuns[runID]
	e.mu.Unlock()
	if ok && cancel != nil {
		cancel(errManualStop)
		return true
	}
	if isActive {
		return false
	}
	stopped, err := e.reconcileStuckRun(context.Background(), runID, "已手动停止当前执行（已清理残留运行态）")
	if err != nil {
		slog.Warn("stop run", "runId", runID, "err", err)
	}
	return stopped
}

// StopRunWait cancels an actively running execution for runID, waits briefly for persistence cleanup,
// or reconciles orphaned running DB state left behind after a process restart.
func (e *Engine) StopRunWait(ctx context.Context, runID string) (bool, error) {
	e.mu.Lock()
	cancel := e.activeCancels[runID]
	doneCh := e.activeRunDone[runID]
	_, isActive := e.activeRuns[runID]
	e.mu.Unlock()

	if isActive && cancel != nil {
		cancel(errManualStop)
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-doneCh:
			_, err := e.reconcileStuckRun(ctx, runID, "已手动停止当前执行")
			if err != nil {
				return false, err
			}
			return true, nil
		case <-timer.C:
			return false, fmt.Errorf("%w: 等待执行退出超时", ErrRunBusy)
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return e.reconcileStuckRun(ctx, runID, "已手动停止当前执行（已清理残留运行态）")
}

// BeginShutdown prevents new executions from acquiring a run lock.
func (e *Engine) BeginShutdown() {
	e.mu.Lock()
	e.shuttingDown = true
	e.mu.Unlock()
}

// StopAllRuns cancels every active async execution and waits up to timeout for goroutines to finish.
func (e *Engine) StopAllRuns(timeout time.Duration) {
	e.mu.Lock()
	e.shuttingDown = true
	cancels := make([]context.CancelCauseFunc, 0, len(e.activeCancels))
	doneChs := make([]chan struct{}, 0, len(e.activeRunDone))
	for _, c := range e.activeCancels {
		if c != nil {
			cancels = append(cancels, c)
		}
	}
	for _, ch := range e.activeRunDone {
		if ch != nil {
			doneChs = append(doneChs, ch)
		}
	}
	e.mu.Unlock()

	for _, c := range cancels {
		c(errServerShutdown)
	}
	if len(doneChs) == 0 {
		return
	}
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for _, ch := range doneChs {
		select {
		case <-ch:
		case <-timer.C:
			return
		}
	}
}

// ReconcileOrphanedRuns cleans up any persisted running state whose in-memory goroutine no longer exists
// (e.g., left behind by an abrupt server crash or restart).
func (e *Engine) ReconcileOrphanedRuns(ctx context.Context) int {
	ids, err := e.store.ListRunningRunIDs(ctx)
	if err != nil {
		slog.Error("list orphaned runs", "err", err)
		return 0
	}
	reconciled := 0
	for _, id := range ids {
		fixed, err := e.reconcileStuckRun(ctx, id, "服务重启中断了上次执行，已自动清理残留运行态，可直接重试继续")
		if err != nil {
			slog.Error("reconcile run", "runId", id, "err", err)
		} else if fixed {
			reconciled++
		}
	}
	return reconciled
}

func (e *Engine) reconcileStuckRun(ctx context.Context, runID, reason string) (bool, error) {
	if err := e.acquireRunLock(runID, &ctx); err != nil {
		if errors.Is(err, ErrRunBusy) || errors.Is(err, ErrWorkspaceBusy) {
			return false, nil
		}
		return false, err
	}
	defer e.releaseRunLock(runID)

	wCtx, wCancel := boundedWriteCtx(ctx)
	defer wCancel()

	var run domain.Run
	changed := false
	if err := e.store.WithTransaction(wCtx, func(tx repo.Store) error {
		var err error
		run, err = tx.GetRun(wCtx, runID)
		if err != nil {
			return err
		}
		task, err := tx.GetTask(wCtx, run.TaskID)
		if err != nil {
			return err
		}
		acts, err := tx.ListNodeActivations(wCtx, run.ID)
		if err != nil {
			return err
		}
		atts, err := tx.ListNodeAttempts(wCtx, run.ID)
		if err != nil {
			return err
		}
		planNodes, err := tx.ListStagePlanNodesByRun(wCtx, run.ID)
		if err != nil {
			return err
		}

		now := time.Now().UTC()

		for i := range atts {
			if atts[i].Status != domain.NodeStatusRunning {
				continue
			}
			atts[i].Status = domain.NodeStatusFailed
			if atts[i].ErrorMessage == "" {
				atts[i].ErrorMessage = reason
			}
			atts[i].FinishedAt = &now
			if atts[i].DurationMS == 0 && !atts[i].StartedAt.IsZero() {
				atts[i].DurationMS = now.Sub(atts[i].StartedAt).Milliseconds()
			}
			if err := tx.UpdateNodeAttempt(wCtx, atts[i]); err != nil {
				return err
			}
			changed = true
		}

		for i := range planNodes {
			if planNodes[i].Status != domain.PlanNodeStatusRunning {
				continue
			}
			planNodes[i].Status = domain.PlanNodeStatusFailed
			if planNodes[i].ErrorMessage == "" {
				planNodes[i].ErrorMessage = reason
			}
			planNodes[i].FinishedAt = &now
			planNodes[i].UpdatedAt = now
			if err := tx.UpdateStagePlanNode(wCtx, planNodes[i]); err != nil {
				return err
			}
			changed = true
		}

		for i := range acts {
			if acts[i].Status != domain.NodeStatusRunning {
				continue
			}
			if acts[i].NodeKey == "distill" || acts[i].EffectiveStageKey() == domain.StageKey("distill") {
				acts[i].Status = domain.NodeStatusFailed
			} else {
				acts[i].Status = domain.NodeStatusBlocked
			}
			acts[i].UpdatedAt = now
			if err := tx.UpdateNodeActivation(wCtx, acts[i]); err != nil {
				return err
			}
			changed = true
		}

		if run.Status == domain.RunStatusRunning || (changed && run.Status == domain.RunStatusPending) {
			run.Status = domain.RunStatusCancelled
			run.UpdatedAt = now
			if err := tx.UpdateRun(wCtx, run); err != nil {
				return err
			}
			changed = true
		}

		status := task.Status
		switch run.Status {
		case domain.RunStatusCancelled:
			status = domain.TaskStatusCancelled
		case domain.RunStatusWaitingHuman, domain.RunStatusFailed:
			if changed {
				status = domain.TaskStatusWaitingHuman
			}
		case domain.RunStatusReadyForAccept:
			if changed {
				status = domain.TaskStatusAccept
			}
		}
		if status != task.Status && task.Status != domain.TaskStatusAccepted {
			runs, err := tx.ListRunsByTask(wCtx, run.TaskID)
			if err != nil {
				return err
			}
			if len(runs) > 0 && runs[0].ID == run.ID {
				task.Status, task.UpdatedAt = status, now
				if err := tx.UpdateTask(wCtx, task); err != nil {
					return err
				}
				changed = true
			}
		}
		return nil
	}); err != nil || !changed {
		return false, err
	}
	e.emitRunSystemEvent(wCtx, run.ID, "", map[string]any{
		"event":   "stage_stopped",
		"message": reason,
	})
	e.notifyEntityChanged("run", run.ID, run.ProjectID, "updated")
	return true, nil
}

// DeleteTask deletes a task and its DB records in one transaction, returning ErrRunBusy
// if any of its runs is actively executing. Git worktrees on disk are preserved safely.
func (e *Engine) DeleteTask(ctx context.Context, taskID string) error {
	runs, err := e.store.ListRunsByTask(ctx, taskID)
	if err != nil {
		return err
	}
	locked := make([]string, 0, len(runs))
	for _, r := range runs {
		if err := e.acquireRunLock(r.ID, &ctx); err != nil {
			for _, id := range locked {
				e.releaseRunLock(id)
			}
			return err
		}
		locked = append(locked, r.ID)
	}
	defer func() {
		for _, id := range locked {
			e.releaseRunLock(id)
		}
	}()
	return e.store.DeleteTaskCascade(ctx, taskID)
}

// Link background work to the same cancellation signal installed when the lock was acquired.
func (e *Engine) registerRunCancel(runID string, cancel context.CancelCauseFunc) {
	e.mu.Lock()
	lease := e.activeRuns[runID]
	e.mu.Unlock()
	if cause := context.Cause(lease); cause != nil {
		cancel(cause)
		return
	}
	context.AfterFunc(lease, func() { cancel(context.Cause(lease)) })
}

// Hub returns the streaming event hub for SSE subscribers.
func (e *Engine) Hub() *EventHub { return e.hub }

func (e *Engine) notifyEntityChanged(entityType, id, projectID, action string) {
	if e.OnEntityChanged != nil {
		e.OnEntityChanged(entityType, id, projectID, action)
	}
}

// Aliases returns a safe copy of the loaded global alias configuration.
func (e *Engine) Aliases() runtime.AliasConfig {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.aliases.Clone()
}

// UpdateAliases atomically replaces the live global alias configuration.
func (e *Engine) UpdateAliases(cfg runtime.AliasConfig) {
	e.mu.Lock()
	e.aliases = cfg.Clone()
	e.mu.Unlock()
}

func (e *Engine) resolveExecMemberID(ctx context.Context, run domain.Run, task domain.Task) string {
	if run.RunnerID != "" && e.runnerHub != nil {
		if id := strings.TrimSpace(e.runnerHub.RunnerMemberID(run.RunnerID)); id != "" {
			return id
		}
	}
	if id := strings.TrimSpace(preferredMemberID(ctx)); id != "" {
		return id
	}
	if id := strings.TrimSpace(task.CurrentAssigneeID); id != "" {
		return id
	}
	return strings.TrimSpace(task.CreatedBy)
}

func (e *Engine) loadUserAliases(ctx context.Context, memberID string) runtime.AliasConfig {
	return runtime.LoadUserAliases(ctx, e.store.GetSetting, memberID)
}

// CreateTaskInput supports minimalist business-first task creation:
// only ProjectID + BusinessSymptom (Title auto-derived if empty) are needed; technical parameters inherit from Project.
type CreateTaskInput struct {
	PreferredMemberID  string                       `json:"-"`
	HandoffNote        string                       `json:"handoffNote,omitempty"`
	CreatedBy          string                       `json:"createdBy,omitempty"`
	AssigneeID         string                       `json:"assigneeId,omitempty"`
	StageOwners        map[domain.StageKey]string   `json:"stageOwners,omitempty"`
	ProjectID          string                       `json:"projectId"`
	Title              string                       `json:"title,omitempty"`
	BusinessSymptom    string                       `json:"businessSymptom"`
	SpecMarkdown       string                       `json:"specMarkdown,omitempty"`
	SeedAsDraft        bool                         `json:"seedAsDraft,omitempty"`
	InitialACs         []domain.AcceptanceCriterion `json:"initialAcs,omitempty"`
	ExternalRef        *domain.ExternalRef          `json:"externalRef,omitempty"`
	WorkflowTemplateID string                       `json:"workflowTemplateId,omitempty"`
	WorkspaceMode      domain.WorkspaceMode         `json:"workspaceMode,omitempty"`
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
	if in.PreferredMemberID != "" {
		ctx = WithPreferredMemberID(ctx, in.PreferredMemberID)
	}
	if strings.TrimSpace(in.ProjectID) == "" {
		return CreateTaskResult{}, fmt.Errorf("projectId is required")
	}
	specMD := strings.TrimSpace(in.SpecMarkdown)
	symptom := strings.TrimSpace(in.BusinessSymptom)
	if symptom == "" && specMD != "" {
		symptom = runtime.ExtractSummaryFromMarkdown(specMD)
		if symptom == "" {
			symptom = specMD
		}
	}
	if specMD == "" && in.SeedAsDraft {
		specMD = symptom
	}

	title := strings.TrimSpace(in.Title)
	if title == "" {
		if specMD != "" {
			title = runtime.ExtractTitleFromMarkdown(specMD)
		}
		if title == "" {
			if symptom == "" {
				return CreateTaskResult{}, fmt.Errorf("title, businessSymptom, or specMarkdown is required")
			}
			title = deriveTitle(symptom)
		}
	}

	proj, err := e.store.GetProject(ctx, in.ProjectID)
	if err != nil {
		return CreateTaskResult{}, fmt.Errorf("load project %q: %w", in.ProjectID, err)
	}

	tplID := strings.TrimSpace(in.WorkflowTemplateID)
	explicitTpl := tplID != ""
	if !explicitTpl {
		tplID = strings.TrimSpace(proj.DefaultWorkflowID)
		if tplID == "" || domain.IsDeprecatedLegacyFlowID(tplID) {
			tplID = domain.TemplateIDStandardDelivery
		}
	}
	if domain.IsDeprecatedLegacyFlowID(tplID) {
		return CreateTaskResult{}, fmt.Errorf("%w: 流程 %q 已停用，新任务必须走完整四阶段（需求澄清 → 技术方案 → 开发实现 → 人工验收）", ErrInvalidAdvance, tplID)
	}
	tpl, err := e.store.GetWorkflowTemplate(ctx, tplID)
	if err != nil {
		return CreateTaskResult{}, fmt.Errorf("load workflow template %q: %w", tplID, err)
	}

	workspacePath := strings.TrimSpace(in.WorkspacePath)
	var resolvedBranch, resolvedBase string
	if !in.WorkspaceMode.IsValid() {
		return CreateTaskResult{}, fmt.Errorf("invalid workspaceMode %q", in.WorkspaceMode)
	}
	if in.WorkspaceMode == domain.WorkspaceModeExistingWorktree && workspacePath == "" {
		return CreateTaskResult{}, errors.New("选择「已有 worktree」时必须指定目录路径")
	}
	if e.runnerHub == nil {
		workspacePath, resolvedBranch, resolvedBase, err = e.resolveWorkspaceSelection(ctx, domain.Run{}, proj, in.WorkspaceMode, workspacePath)
		if err != nil {
			return CreateTaskResult{}, err
		}
	}

	// Anchor baseCommit from the target git repository at Run creation time so isolated worktrees
	// never drift to a moving branch tip if HEAD changes before coding starts.
	baseCommit := strings.TrimSpace(in.HeadCommit)
	if baseCommit == "" {
		baseCommit = resolvedBase
	}
	worktreeBranch := strings.TrimSpace(in.WorktreeBranch)
	if worktreeBranch == "" && resolvedBranch != "" {
		worktreeBranch = resolvedBranch
	}

	now := time.Now().UTC()
	sourceACs := in.InitialACs
	if len(sourceACs) == 0 && specMD != "" {
		sourceACs = runtime.ExtractACsFromMarkdown(specMD)
	}
	acs := make([]domain.AcceptanceCriterion, len(sourceACs))
	for i, ac := range sourceACs {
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

	summary := symptom
	if summary == "" && specMD != "" {
		summary = runtime.ExtractSummaryFromMarkdown(specMD)
	}

	flow := domain.DeliveryFlowFromTemplate(tpl)
	if err := domain.ValidateAndNormalizeDeliveryFlow(&flow); err != nil {
		if !explicitTpl && tplID != domain.TemplateIDStandardDelivery {
			tpl, err = e.store.GetWorkflowTemplate(ctx, domain.TemplateIDStandardDelivery)
			if err != nil {
				return CreateTaskResult{}, fmt.Errorf("load fallback workflow template %q: %w", domain.TemplateIDStandardDelivery, err)
			}
			flow = domain.DeliveryFlowFromTemplate(tpl)
			if err := domain.ValidateAndNormalizeDeliveryFlow(&flow); err != nil {
				return CreateTaskResult{}, fmt.Errorf("%w: %v", ErrInvalidAdvance, err)
			}
		} else {
			return CreateTaskResult{}, fmt.Errorf("%w: %v", ErrInvalidAdvance, err)
		}
	}
	for i := range tpl.Nodes {
		tpl.Nodes[i].CanSkip = false
	}
	entryStage, hasEntry := flow.EntryStage()
	seedClarify := in.SeedAsDraft && specMD != "" && hasEntry && entryStage.Key == domain.StageClarify
	initialTaskStatus := domain.TaskStatusDraft
	initialRunStatus := domain.RunStatusPending
	if seedClarify {
		initialTaskStatus = domain.TaskStatusWaitingHuman
		initialRunStatus = domain.RunStatusWaitingHuman
	}

	owners := make(map[domain.StageKey]string)
	for stage, id := range proj.DefaultStageOwners {
		owners[stage] = id
	}
	for stage, id := range in.StageOwners {
		owners[stage] = id
	}
	for _, stage := range []domain.StageKey{domain.StageClarify, domain.StageAccept} {
		if owners[stage] == "" && in.CreatedBy != "" {
			owners[stage] = in.CreatedBy
		}
	}
	if err := ValidateStageOwners(ctx, e.store, owners); err != nil {
		return CreateTaskResult{}, err
	}
	if err := validateAssignee(ctx, e.store, in.CreatedBy); err != nil {
		return CreateTaskResult{}, err
	}
	assignee := firstOwner(in.AssigneeID, owners[domain.StageClarify], in.CreatedBy)
	if err := validateAssignee(ctx, e.store, assignee); err != nil {
		return CreateTaskResult{}, err
	}
	task := domain.Task{
		HandoffNote:       strings.TrimSpace(in.HandoffNote),
		CreatedBy:         in.CreatedBy,
		CurrentAssigneeID: assignee,
		StageOwners:       owners,
		ID:                uuid.NewString(),
		ProjectID:         proj.ID,
		Title:             title,
		BusinessSymptom:   symptom,
		AgreementVersion:  1,
		Agreement: domain.WorkAgreement{
			Version:      1,
			Summary:      summary,
			SpecMarkdown: specMD,
			ACs:          acs,
			UpdatedAt:    now,
		},
		Status:      initialTaskStatus,
		ExternalRef: in.ExternalRef,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	run := domain.Run{
		ID:                 uuid.NewString(),
		TaskID:             task.ID,
		ProjectID:          proj.ID,
		WorkflowTemplateID: tpl.ID,
		TemplateSnapshot:   tpl,
		FlowSnapshot:       &flow,
		WorkspaceMode:      in.WorkspaceMode,
		WorkspacePath:      workspacePath,
		WorktreeBranch:     worktreeBranch,
		BaseCommit:         baseCommit,
		CurrentHeadCommit:  baseCommit,
		ModelOverrides:     in.ModelOverrides,
		Status:             initialRunStatus,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	var entrySOPPtr *domain.StageSOP
	if hasEntry && domain.SupportsStageSOP(entryStage.Key) {
		resolvedSOP := e.ResolveStageSOP(ctx, proj.ID, entryStage.Key, tpl)
		entrySOPPtr = &resolvedSOP
	}
	var initialNotification *domain.Notification
	if err := e.store.WithTransaction(ctx, func(tx repo.Store) error {
		if err := tx.CreateTask(ctx, task); err != nil {
			return fmt.Errorf("create task: %w", err)
		}
		if err := tx.CreateRun(ctx, run); err != nil {
			return fmt.Errorf("create run: %w", err)
		}

		// Pre-create initial StageActivation for the entry L1 stage, freezing its resolved StageSOP.
		if hasEntry {
			actStatus := domain.NodeStatusPending
			triggeredBy := "initial"
			if seedClarify {
				actStatus = domain.NodeStatusWaitingHuman
				triggeredBy = "import"
			}
			act := domain.NodeActivation{
				ID:            uuid.NewString(),
				RunID:         run.ID,
				NodeKey:       string(entryStage.Key),
				StageKey:      entryStage.Key,
				SOPSnapshot:   entrySOPPtr,
				BranchKey:     "main",
				WorkspacePath: workspacePath,
				Round:         1,
				Status:        actStatus,
				TriggeredBy:   triggeredBy,
				CreatedAt:     now,
				UpdatedAt:     now,
			}
			if err := tx.CreateNodeActivation(ctx, act); err != nil {
				return fmt.Errorf("create initial activation: %w", err)
			}

			if seedClarify {
				replyText := "已导入外部需求原文作为初始草案。如果内容已足够清晰，可直接点击「确认冻结」进入下一阶段；若想补全边界、拆分验收场景或排查模糊点，可点击「AI 清洗梳理一轮」。"
				if len(acs) > 0 {
					replyText = fmt.Sprintf("已导入外部需求原文并自动提取 %d 条候选验收场景。可直接点击「确认冻结」进入下一阶段，或点击「AI 清洗梳理一轮」先做一轮结构化梳理与查漏补缺。", len(acs))
				}
				seedPayload, _ := json.Marshal(map[string]any{
					"verdict":         "need_human",
					"assistant_reply": replyText,
					"draft_markdown":  specMD,
					"restatement":     summary,
					"acs":             acs,
					"imported":        true,
				})
				stepKey := "clarify"
				if entrySOPPtr != nil && entrySOPPtr.PrimaryAgentStepKey() != "" {
					stepKey = entrySOPPtr.PrimaryAgentStepKey()
				}
				attempt := domain.NodeAttempt{
					ID:               uuid.NewString(),
					ActivationID:     act.ID,
					RunID:            run.ID,
					TaskID:           task.ID,
					NodeKey:          stepKey,
					StageKey:         domain.StageClarify,
					StepKey:          stepKey,
					StepKind:         domain.StepKindAgent,
					AttemptNumber:    1,
					AgreementVersion: task.AgreementVersion,
					HeadCommit:       baseCommit,
					ResolvedProvider: "import",
					ResolvedModel:    "markdown",
					Status:           domain.NodeStatusWaitingHuman,
					GateTool:         "submit_clarify_result",
					GateVerdict:      "need_human",
					GatePayloadJSON:  string(seedPayload),
					StartedAt:        now,
					FinishedAt:       &now,
				}
				if err := tx.CreateNodeAttempt(ctx, attempt); err != nil {
					return fmt.Errorf("create imported clarify draft attempt: %w", err)
				}
				if err := upsertStageHumanGate(ctx, tx, domain.StageClarify, task, run, attempt, seedPayload); err != nil {
					return err
				}
			}
		}

		if assignee != "" && assignee != in.CreatedBy {
			var err error
			initialNotification, err = persistAssignment(ctx, tx, task, "", in.CreatedBy, "", domain.AssignReasonTaskCreated, task.HandoffNote)
			return err
		}
		return nil
	}); err != nil {
		return CreateTaskResult{}, err
	}
	e.taskCreated(task, initialNotification)
	return CreateTaskResult{Task: task, Run: run}, nil
}

// CreateTaskAndRunInTransaction joins task creation to a caller's related writes.
// Call the returned function after the outer transaction commits to publish the creation and assignment.
func (e *Engine) CreateTaskAndRunInTransaction(ctx context.Context, tx repo.Store, in CreateTaskInput) (CreateTaskResult, func(), error) {
	writer := NewEngine(tx, nil, nil, e.Aliases(), nil)
	writer.SetRunnerHub(e.runnerHub)
	var notification *domain.Notification
	writer.OnNotificationCreated = func(n domain.Notification) { notification = &n }
	result, err := writer.CreateTaskAndRun(ctx, in)
	if err != nil {
		return CreateTaskResult{}, nil, err
	}
	return result, func() { e.taskCreated(result.Task, notification) }, nil
}

func (e *Engine) taskCreated(task domain.Task, notification *domain.Notification) {
	if notification != nil && e.OnNotificationCreated != nil {
		e.OnNotificationCreated(*notification)
	}
	e.notifyEntityChanged("task", task.ID, task.ProjectID, "created")
}

// SwitchRunWorkflow swaps the DeliveryFlow / WorkflowTemplate of an untouched Run before real execution
// (0 attempts, OR an untouched imported-markdown seed draft) and reconciles the initial activation.
func (e *Engine) SwitchRunWorkflow(ctx context.Context, runID, workflowTemplateID string) (domain.Run, error) {
	if err := e.acquireRunLock(runID, &ctx); err != nil {
		return domain.Run{}, err
	}
	defer e.releaseRunLock(runID)

	run, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return domain.Run{}, err
	}
	task, err := e.store.GetTask(ctx, run.TaskID)
	if err != nil {
		return domain.Run{}, err
	}
	if task.Status == domain.TaskStatusAccepted || run.Status == domain.RunStatusRunning {
		return domain.Run{}, fmt.Errorf("%w: 当前状态不允许切换研发流程", ErrInvalidAdvance)
	}
	activations, err := e.store.ListNodeActivations(ctx, run.ID)
	if err != nil {
		return domain.Run{}, err
	}
	attempts, err := e.store.ListNodeAttempts(ctx, run.ID)
	if err != nil {
		return domain.Run{}, err
	}

	isZeroAttempt := len(attempts) == 0
	isSeedDraft := len(attempts) == 1 && attempts[0].ResolvedProvider == "import"
	if !isZeroAttempt && !isSeedDraft {
		return domain.Run{}, fmt.Errorf("%w: 任务已开始执行，无法中途更换研发流程", ErrInvalidAdvance)
	}
	for _, a := range activations {
		if a.Status == domain.NodeStatusSucceeded || a.Status == domain.NodeStatusSkipped || a.Status == domain.NodeStatusRunning {
			return domain.Run{}, fmt.Errorf("%w: 任务已有推进或跳过记录，无法中途更换研发流程", ErrInvalidAdvance)
		}
		if isZeroAttempt && (a.Status != domain.NodeStatusPending || a.TriggeredBy != "initial") {
			return domain.Run{}, fmt.Errorf("%w: 任务状态已变化，无法中途更换研发流程", ErrInvalidAdvance)
		}
	}

	if domain.IsDeprecatedLegacyFlowID(workflowTemplateID) {
		return domain.Run{}, fmt.Errorf("%w: 流程 %q 已停用，仅支持完整四阶段研发流程", ErrInvalidAdvance, workflowTemplateID)
	}
	tpl, err := e.store.GetWorkflowTemplate(ctx, workflowTemplateID)
	if err != nil {
		return domain.Run{}, err
	}
	if tpl.ProjectID != "" && tpl.ProjectID != run.ProjectID {
		return domain.Run{}, fmt.Errorf("%w: 研发流程 %q 不属于当前项目", ErrInvalidAdvance, workflowTemplateID)
	}

	now := time.Now().UTC()
	flow := domain.DeliveryFlowFromTemplate(tpl)
	if err := domain.ValidateAndNormalizeDeliveryFlow(&flow); err != nil {
		return domain.Run{}, fmt.Errorf("%w: %v", ErrInvalidAdvance, err)
	}
	for i := range tpl.Nodes {
		tpl.Nodes[i].CanSkip = false
	}
	run.WorkflowTemplateID = tpl.ID
	run.TemplateSnapshot = tpl
	run.FlowSnapshot = &flow
	run.UpdatedAt = now

	entryStage, hasEntry := flow.EntryStage()
	var sopPtr *domain.StageSOP
	if hasEntry && domain.SupportsStageSOP(entryStage.Key) {
		sop := e.ResolveStageSOP(ctx, run.ProjectID, entryStage.Key, tpl)
		sopPtr = &sop
	}
	if err := e.store.WithTransaction(ctx, func(tx repo.Store) error {
		task, err := tx.GetTask(ctx, run.TaskID)
		if err != nil {
			return err
		}
		if isZeroAttempt {
			for _, a := range activations {
				if err := tx.DeleteNodeActivation(ctx, a.ID); err != nil {
					return err
				}
			}
			if hasEntry {
				newAct := domain.NodeActivation{
					ID:            uuid.NewString(),
					RunID:         run.ID,
					NodeKey:       string(entryStage.Key),
					StageKey:      entryStage.Key,
					SOPSnapshot:   sopPtr,
					BranchKey:     "main",
					WorkspacePath: run.WorkspacePath,
					Round:         1,
					Status:        domain.NodeStatusPending,
					TriggeredBy:   "initial",
					CreatedAt:     now,
					UpdatedAt:     now,
				}
				if err := tx.CreateNodeActivation(ctx, newAct); err != nil {
					return err
				}
			}
		} else {
			// Untouched imported markdown seed draft: remove old unexecuted seed attempt & activations
			// cleanly so switching to a non-clarify flow starts cleanly at Round 1 with Agreement & ACs intact.
			if err := cancelPendingGatesForStages(ctx, tx, run.ID, []domain.StageKey{domain.StageClarify}, now); err != nil {
				return err
			}
			seed := attempts[0]
			if err := tx.DeleteNodeAttempt(ctx, seed.ID); err != nil {
				return err
			}
			for _, a := range activations {
				if err := tx.DeleteNodeActivation(ctx, a.ID); err != nil {
					return err
				}
			}

			if hasEntry {
				if entryStage.Key == domain.StageClarify {
					newAct := domain.NodeActivation{
						ID:            uuid.NewString(),
						RunID:         run.ID,
						NodeKey:       string(domain.StageClarify),
						StageKey:      domain.StageClarify,
						SOPSnapshot:   sopPtr,
						BranchKey:     "main",
						WorkspacePath: run.WorkspacePath,
						Round:         1,
						Status:        domain.NodeStatusWaitingHuman,
						TriggeredBy:   "import",
						CreatedAt:     now,
						UpdatedAt:     now,
					}
					if err := tx.CreateNodeActivation(ctx, newAct); err != nil {
						return err
					}
					stepKey := "clarify"
					if sopPtr != nil && sopPtr.PrimaryAgentStepKey() != "" {
						stepKey = sopPtr.PrimaryAgentStepKey()
					}
					newSeed := domain.NodeAttempt{
						ID:               uuid.NewString(),
						ActivationID:     newAct.ID,
						RunID:            run.ID,
						TaskID:           task.ID,
						NodeKey:          stepKey,
						StageKey:         domain.StageClarify,
						StepKey:          stepKey,
						StepKind:         domain.StepKindAgent,
						AttemptNumber:    1,
						AgreementVersion: task.AgreementVersion,
						HeadCommit:       seed.HeadCommit,
						ResolvedProvider: "import",
						ResolvedModel:    "markdown",
						Status:           domain.NodeStatusWaitingHuman,
						GateTool:         "submit_clarify_result",
						GateVerdict:      "need_human",
						GatePayloadJSON:  seed.GatePayloadJSON,
						StartedAt:        now,
						FinishedAt:       &now,
					}
					if err := tx.CreateNodeAttempt(ctx, newSeed); err != nil {
						return err
					}
					if err := upsertStageHumanGate(ctx, tx, domain.StageClarify, task, run, newSeed, json.RawMessage(seed.GatePayloadJSON)); err != nil {
						return err
					}
					run.Status = domain.RunStatusWaitingHuman
					task.Status = domain.TaskStatusWaitingHuman
				} else {
					newAct := domain.NodeActivation{
						ID:            uuid.NewString(),
						RunID:         run.ID,
						NodeKey:       string(entryStage.Key),
						StageKey:      entryStage.Key,
						SOPSnapshot:   sopPtr,
						BranchKey:     "main",
						WorkspacePath: run.WorkspacePath,
						Round:         1,
						Status:        domain.NodeStatusPending,
						TriggeredBy:   "initial",
						CreatedAt:     now,
						UpdatedAt:     now,
					}
					if err := tx.CreateNodeActivation(ctx, newAct); err != nil {
						return err
					}
					run.Status = domain.RunStatusPending
					task.Status = domain.TaskStatusDraft
				}
				task.UpdatedAt = now
				if err := tx.UpdateTask(ctx, task); err != nil {
					return err
				}
			}
		}

		if err := tx.UpdateRun(ctx, run); err != nil {
			return err
		}
		return nil
	}); err != nil {
		return domain.Run{}, err
	}
	e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
		"event":   "workflow_switched",
		"flowId":  flow.ID,
		"message": fmt.Sprintf("已切换研发流程为「%s」", flow.Name),
	})
	e.notifyEntityChanged("run", run.ID, run.ProjectID, "updated")
	return run, nil
}

// ExecuteNodeInput controls execution of a single node activation/attempt.
type ExecuteNodeInput struct {
	PreferredMemberID      string `json:"-"`
	UnresolvedReworkSource string
	UnresolvedReworkItems  []string
	PriorReviewAttemptNum  int
	PriorReviewIssues      []string
	PriorReviewHeadCommit  string
	RunID                  string
	NodeKey                string
	BranchKey              string
	ActivationID           string // optional: claim or continue a specific activation (e.g. multi-turn reply or acceptance_reject)
	TriggeredBy            string
	ModelAlias             string
	ModelOverride          *domain.ModelSpec
	PromptOverride         string
	ResumeSession          string
	ConversationContext    string
	HeadCommit             string
	ChangedPaths           []string
	PlanSummary            string
	PlanCatalog            *domain.PlanCatalog
	PlanNodeSpec           *domain.PlanNodeSpec
	PlanNodeCount          int
	PlanNodeKey            string
	UpstreamOutputs        map[string]map[string]any
	ItemPayloadJSON        string
	ItemIndex              int
	ReviewDiffMode         string
	ReviewDeltaPaths       []string
	ReviewDiff             string
	CheckerReport          *domain.CheckerReport
	SkipAutoReceipt        bool
}

// ExecuteNode acquires the per-Run lock and executes one node attempt.
func (e *Engine) ExecuteNode(ctx context.Context, in ExecuteNodeInput) (domain.NodeAttempt, error) {
	if err := e.acquireRunLock(in.RunID, &ctx); err != nil {
		return domain.NodeAttempt{}, err
	}
	defer e.releaseRunLock(in.RunID)
	return e.executeNodeLocked(ctx, in)
}

// executeNodeLocked runs one stage or legacy node attempt while the caller holds the per-Run lock.
func (e *Engine) executeNodeLocked(ctx context.Context, in ExecuteNodeInput) (domain.NodeAttempt, error) {
	run, err := e.store.GetRun(ctx, in.RunID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	nodeSpec, ok := run.TemplateSnapshot.NodeByKey(in.NodeKey)
	if !ok && !domain.IsValidStageKey(domain.StageKey(in.NodeKey)) {
		// Check whether in.NodeKey is a step key configured inside any L2 StageSOP.
		matchedStage := domain.StageKey("")
		for _, sk := range domain.SOPSupportedStages() {
			sop := e.ResolveStageSOP(ctx, run.ProjectID, sk, run.TemplateSnapshot)
			if _, exists := sop.StepByKey(in.NodeKey); exists {
				matchedStage = sk
				break
			}
		}
		if matchedStage == "" {
			return domain.NodeAttempt{}, fmt.Errorf("node or step %q not found in run %q", in.NodeKey, run.ID)
		}
		action := StageActionReplayFromStep
		if in.SkipAutoReceipt {
			action = StageActionRetryStep
		}
		return e.runStageLocked(ctx, RunStageInput{
			RunID:               in.RunID,
			StageKey:            matchedStage,
			ActivationID:        in.ActivationID,
			TriggeredBy:         in.TriggeredBy,
			Action:              action,
			TargetStepKey:       in.NodeKey,
			ModelAlias:          in.ModelAlias,
			ModelOverride:       in.ModelOverride,
			PromptOverride:      in.PromptOverride,
			ConversationContext: in.ConversationContext,
			ResumeSessionID:     in.ResumeSession,
		})
	}

	if nodeSpec.Kind == "distill" || in.NodeKey == "distill" {
		return e.executeDistillLocked(ctx, run, nodeSpec, in)
	}

	stageKey := domain.StageKey(in.NodeKey)
	if ok && domain.IsValidStageKey(domain.StageKey(nodeSpec.Kind)) {
		stageKey = domain.StageKey(nodeSpec.Kind)
	} else if !domain.IsValidStageKey(stageKey) {
		stageKey = domain.StageImplement
	}

	action := StageActionStart
	targetStep := ""
	if ok && (nodeSpec.Kind == "check" || nodeSpec.Kind == "review") {
		targetStep = nodeSpec.Key
		action = StageActionReplayFromStep
		if in.SkipAutoReceipt {
			action = StageActionRetryStep
		}
	}

	return e.runStageLocked(ctx, RunStageInput{
		RunID:               in.RunID,
		StageKey:            stageKey,
		ActivationID:        in.ActivationID,
		TriggeredBy:         in.TriggeredBy,
		Action:              action,
		TargetStepKey:       targetStep,
		ModelAlias:          in.ModelAlias,
		ModelOverride:       in.ModelOverride,
		PromptOverride:      in.PromptOverride,
		ConversationContext: in.ConversationContext,
		ResumeSessionID:     in.ResumeSession,
	})
}

// DistillTriggerResult reports the state of triggering or inspecting post-acceptance distillation.
type DistillTriggerResult struct {
	Accepted         bool   `json:"accepted,omitempty"`
	Status           string `json:"status"` // running | succeeded | failed
	AttemptID        string `json:"attemptId,omitempty"`
	CandidateCount   int    `json:"candidateCount,omitempty"`
	ErrorMessage     string `json:"errorMessage,omitempty"`
	AlreadyRunning   bool   `json:"alreadyRunning,omitempty"`
	AlreadySucceeded bool   `json:"alreadySucceeded,omitempty"`
}

// TriggerDistill starts or returns the post-acceptance knowledge distillation for a completed Run.
func (e *Engine) TriggerDistill(ctx context.Context, runID string, async bool) (DistillTriggerResult, error) {
	run, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return DistillTriggerResult{}, err
	}
	task, err := e.store.GetTask(ctx, run.TaskID)
	if err != nil {
		return DistillTriggerResult{}, err
	}
	if task.Status != domain.TaskStatusAccepted {
		return DistillTriggerResult{}, fmt.Errorf("%w: 仅已验收通过的任务支持执行知识沉淀", ErrInvalidAdvance)
	}

	attempts, _ := e.store.ListNodeAttempts(ctx, run.ID)
	if latest := latestDistillAttempt(attempts); latest != nil {
		if latest.Status == domain.NodeStatusRunning {
			return DistillTriggerResult{
				Status:         "running",
				AttemptID:      latest.ID,
				AlreadyRunning: true,
			}, nil
		}
		if latest.Status == domain.NodeStatusSucceeded {
			return DistillTriggerResult{
				Status:           "succeeded",
				AttemptID:        latest.ID,
				CandidateCount:   parseDistillCandidateCount(*latest),
				AlreadySucceeded: true,
			}, nil
		}
	}

	if err := e.acquireRunLock(run.ID, &ctx); err != nil {
		// If background distill just claimed the Run lock, return running idempotently if attempt is present.
		attemptsNow, _ := e.store.ListNodeAttempts(ctx, run.ID)
		if latest := latestDistillAttempt(attemptsNow); latest != nil && latest.Status == domain.NodeStatusRunning {
			return DistillTriggerResult{
				Status:         "running",
				AttemptID:      latest.ID,
				AlreadyRunning: true,
			}, nil
		}
		return DistillTriggerResult{}, err
	}

	// Re-check idempotency under Run lock.
	attempts, _ = e.store.ListNodeAttempts(ctx, run.ID)
	if latest := latestDistillAttempt(attempts); latest != nil {
		if latest.Status == domain.NodeStatusRunning {
			e.releaseRunLock(run.ID)
			return DistillTriggerResult{
				Status:         "running",
				AttemptID:      latest.ID,
				AlreadyRunning: true,
			}, nil
		}
		if latest.Status == domain.NodeStatusSucceeded {
			e.releaseRunLock(run.ID)
			return DistillTriggerResult{
				Status:           "succeeded",
				AttemptID:        latest.ID,
				CandidateCount:   parseDistillCandidateCount(*latest),
				AlreadySucceeded: true,
			}, nil
		}
	}

	if async {
		bgCtx, cancel := newRunContext(ctx, defaultRunSafetyTimeout)
		e.registerRunCancel(run.ID, cancel)
		go e.runDistillInBackgroundLocked(bgCtx, cancel, run.ID)
		return DistillTriggerResult{
			Accepted: true,
			Status:   "running",
		}, nil
	}

	defer e.releaseRunLock(run.ID)
	spec, _ := run.TemplateSnapshot.NodeByKey("distill")
	att, execErr := e.executeDistillLocked(ctx, run, spec, ExecuteNodeInput{
		RunID:       run.ID,
		NodeKey:     "distill",
		TriggeredBy: "manual",
	})
	if execErr != nil {
		return DistillTriggerResult{
			Status:       "failed",
			AttemptID:    att.ID,
			ErrorMessage: execErr.Error(),
		}, execErr
	}
	return DistillTriggerResult{
		Status:         "succeeded",
		AttemptID:      att.ID,
		CandidateCount: parseDistillCandidateCount(att),
	}, nil
}

func latestDistillAttempt(attempts []domain.NodeAttempt) *domain.NodeAttempt {
	for i := len(attempts) - 1; i >= 0; i-- {
		a := &attempts[i]
		if a.NodeKey == "distill" || a.EffectiveStepKey() == "distill" {
			return a
		}
	}
	return nil
}

func (e *Engine) runDistillInBackgroundLocked(bgCtx context.Context, cancel context.CancelCauseFunc, runID string) {
	defer e.releaseRunLock(runID)
	defer func() {
		if r := recover(); r != nil {
			slog.Error("panic in runDistillInBackgroundLocked", "runId", runID, "panic", r)
		}
	}()
	defer cancel(nil)
	run, err := e.store.GetRun(bgCtx, runID)
	if err != nil {
		return
	}
	spec, _ := run.TemplateSnapshot.NodeByKey("distill")
	if _, err := e.executeDistillLocked(bgCtx, run, spec, ExecuteNodeInput{
		RunID:       runID,
		NodeKey:     "distill",
		TriggeredBy: "accept",
	}); err != nil {
		slog.Warn("post-accept distill finished with error", "runId", runID, "err", err)
	}
}

func (e *Engine) executeDistillLocked(ctx context.Context, run domain.Run, nodeSpec domain.WorkflowNodeSpec, in ExecuteNodeInput) (domain.NodeAttempt, error) {
	if nodeSpec.Key == "" {
		nodeSpec = domain.WorkflowNodeSpec{
			Key:        "distill",
			Name:       "知识与经验蒸馏",
			Kind:       "distill",
			Handoff:    domain.HandoffAgent,
			ModelAlias: "fast",
			GateTool:   "submit_distill_result",
		}
	}
	task, err := e.store.GetTask(ctx, run.TaskID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	if task.Status != domain.TaskStatusAccepted {
		return domain.NodeAttempt{}, fmt.Errorf("%w: 仅已验收通过的任务支持执行知识沉淀", ErrInvalidAdvance)
	}
	attempts, err := e.store.ListNodeAttempts(ctx, run.ID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	if latest := latestDistillAttempt(attempts); latest != nil {
		if latest.Status == domain.NodeStatusRunning {
			return domain.NodeAttempt{}, ErrRunBusy
		}
		if latest.Status == domain.NodeStatusSucceeded {
			return domain.NodeAttempt{}, ErrInvalidAdvance
		}
	}
	proj, err := e.store.GetProject(ctx, run.ProjectID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}

	knowledgeInput, knowledgeErr := e.freezeKnowledge(ctx, proj.ID)
	if knowledgeErr != nil {
		return domain.NodeAttempt{}, knowledgeErr
	}

	branchKey := in.BranchKey
	if branchKey == "" {
		branchKey = "main"
	}
	triggeredBy := in.TriggeredBy
	if triggeredBy == "" {
		triggeredBy = "accept"
	}

	activations, err := e.store.ListNodeActivations(ctx, run.ID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	round := 1
	for _, a := range activations {
		if a.NodeKey == nodeSpec.Key && a.BranchKey == branchKey && a.Round >= round {
			round = a.Round + 1
		}
	}
	now := time.Now().UTC()

	userAliases := e.loadUserAliases(ctx, e.resolveExecMemberID(ctx, run, task))

	// Resolve model BEFORE persisting running state so resolution failures still leave a visible failed attempt.
	resolved, resolveErr := runtime.ResolveModel(runtime.ModelResolutionInput{
		AttemptOverrideSpec:  in.ModelOverride,
		AttemptOverrideAlias: in.ModelAlias,
		NodeAlias:            nodeSpec.ModelAlias,
		RunModelOverrides:    run.ModelOverrides,
		UserDefaultAlias:     userAliases.DefaultAlias,
		UserAliases:          userAliases.Aliases,
		ProjectDefaultAlias:  proj.DefaultModelAlias,
		ProjectAliases:       proj.ModelAliases,
		Global:               e.Aliases(),
	})

	act := domain.NodeActivation{
		ID:            uuid.NewString(),
		RunID:         run.ID,
		NodeKey:       nodeSpec.Key,
		BranchKey:     branchKey,
		WorkspacePath: run.WorkspacePath,
		Round:         round,
		Status:        domain.NodeStatusRunning,
		TriggeredBy:   triggeredBy,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	attempt := domain.NodeAttempt{
		ID:               uuid.NewString(),
		ActivationID:     act.ID,
		RunID:            run.ID,
		TaskID:           task.ID,
		NodeKey:          nodeSpec.Key,
		StepKey:          nodeSpec.Key,
		AttemptNumber:    1,
		AgreementVersion: task.AgreementVersion,
		HeadCommit:       run.CurrentHeadCommit,
		ModelAlias:       resolved.Alias,
		ResolvedProvider: resolved.Spec.Provider,
		ResolvedModel:    resolved.Spec.Model,
		PromptOverride:   in.PromptOverride,
		Status:           domain.NodeStatusRunning,
		GateTool:         nodeSpec.GateTool,
		StartedAt:        now,
	}

	if resolveErr != nil {
		act.Status = domain.NodeStatusFailed
		attempt.Status = domain.NodeStatusFailed
		attempt.ErrorMessage = resolveErr.Error()
		attempt.FinishedAt = &now
		_ = e.store.CreateNodeActivation(ctx, act)
		_ = e.store.CreateNodeAttempt(ctx, attempt)
		e.emitRunSystemEvent(ctx, run.ID, attempt.ID, map[string]any{
			"event":   "distill_finished",
			"status":  "failed",
			"error":   resolveErr.Error(),
			"message": "知识沉淀未启动（模型解析失败）：" + resolveErr.Error(),
		})
		e.notifyEntityChanged("run", run.ID, run.ProjectID, "updated")
		return attempt, resolveErr
	}

	if err := e.store.CreateNodeActivation(ctx, act); err != nil {
		return domain.NodeAttempt{}, err
	}
	if err := e.store.CreateNodeAttempt(ctx, attempt); err != nil {
		return domain.NodeAttempt{}, err
	}

	e.emitRunSystemEvent(ctx, run.ID, attempt.ID, map[string]any{
		"event":   "distill_started",
		"message": "任务已验收，正在后台提炼可复用项目经验…",
	})

	distillPrompt, breakdown := buildDistillPrompt(task, run, nodeSpec, e.loadDistillContextSummary(ctx, task.ID, run.ID), in.PromptOverride)
	attemptTimeout := 20 * time.Minute
	switch nodeSpec.Kind {
	case "distill":
		attemptTimeout = 10 * time.Minute
	case "implement":
		attemptTimeout = 45 * time.Minute
	}
	execRes, execErr := e.executor.Execute(ctx, runtime.ExecuteRequest{
		AttemptTimeout:    attemptTimeout,
		PromptBreakdown:   &breakdown,
		Knowledge:         knowledgeInput,
		AttemptID:         attempt.ID,
		ProjectID:         proj.ID,
		NoCodeAccess:      true,
		PreferredMemberID: preferredMemberID(ctx),
		Model:             resolved.Spec,
		Prompt:            distillPrompt,
		GateTool:          nodeSpec.GateTool,
		InjectionMeta: &runtime.ExecutionInjectionMeta{
			StageKey:       "distill",
			StepKey:        nodeSpec.Key,
			StepName:       nodeSpec.Name,
			PromptTemplate: nodeSpec.PromptTemplate,
			PromptOverride: in.PromptOverride,
		},
		ReadOnly:       true,
		SandboxKey:     act.ID,
		MaxGateRetries: 2,
		OnEvent: func(se runtime.StreamEvent) {
			e.emitAttemptEvent(ctx, run.ID, attempt.ID, se.Type, se.Payload)
		},
	})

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

	if execErr != nil {
		attempt.Status = domain.NodeStatusFailed
		if errors.Is(execErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			attempt.ErrorMessage = cancelReasonMessage(ctx, execErr, "distill")
		} else {
			attempt.ErrorMessage = execErr.Error()
		}
		act.Status = domain.NodeStatusFailed
	} else if execRes.GateSubmission == nil {
		execErr = fmt.Errorf("未调用 %s 提交蒸馏结果", nodeSpec.GateTool)
		attempt.Status = domain.NodeStatusFailed
		attempt.ErrorMessage = execErr.Error()
		act.Status = domain.NodeStatusFailed
	} else {
		attempt.GateVerdict = execRes.GateSubmission.Verdict
		attempt.GatePayloadJSON = string(execRes.GateSubmission.Payload)
		var parsed struct {
			Verdict    string `json:"verdict"`
			Candidates []struct {
				Kind           string   `json:"kind"`
				Title          string   `json:"title"`
				Content        string   `json:"content"`
				Repo           string   `json:"repo"`
				Tags           []string `json:"tags"`
				EvidenceAnchor string   `json:"evidence_anchor"`
				TTLDays        int      `json:"ttl_days"`
			} `json:"candidates"`
		}
		if parseErr := json.Unmarshal(execRes.GateSubmission.Payload, &parsed); parseErr != nil {
			execErr = fmt.Errorf("解析蒸馏提交结果失败: %w", parseErr)
			attempt.Status = domain.NodeStatusFailed
			attempt.ErrorMessage = execErr.Error()
			act.Status = domain.NodeStatusFailed
		} else if strings.TrimSpace(parsed.Verdict) != "pass" {
			execErr = fmt.Errorf("蒸馏裁决为 %q，未提交有效结果", parsed.Verdict)
			attempt.Status = domain.NodeStatusFailed
			attempt.ErrorMessage = execErr.Error()
			act.Status = domain.NodeStatusFailed
		} else if len(parsed.Candidates) > 2 {
			execErr = fmt.Errorf("候选经验超过上限（最多 2 条，实际 %d 条）", len(parsed.Candidates))
			attempt.Status = domain.NodeStatusFailed
			attempt.ErrorMessage = execErr.Error()
			act.Status = domain.NodeStatusFailed
		} else {
			items := make([]domain.KnowledgeItem, 0, len(parsed.Candidates))
			createdIDs := make([]string, 0, len(parsed.Candidates))
			seen := make(map[string]bool)
			if parsed.Candidates == nil {
				execErr = fmt.Errorf("candidates 必须为数组")
			}
			for idx, cand := range parsed.Candidates {
				title := strings.TrimSpace(cand.Title)
				content := strings.TrimSpace(cand.Content)
				anchor := strings.TrimSpace(cand.EvidenceAnchor)
				if title == "" || content == "" || anchor == "" {
					execErr = fmt.Errorf("第 %d 条候选经验缺少 title / content / evidence_anchor", idx+1)
					break
				}
				kind := domain.NormalizeKnowledgeKind(cand.Kind)
				if err := domain.ValidateKnowledgeKind(kind); err != nil {
					execErr = err
					break
				}
				if cand.TTLDays < 0 {
					execErr = fmt.Errorf("ttl_days 必须大于等于 0")
					break
				}
				if legacyRepo := strings.TrimSpace(cand.Repo); legacyRepo != "" {
					cand.Tags = append(cand.Tags, legacyRepo)
				}
				items = append(items, domain.KnowledgeItem{
					ProjectID: run.ProjectID, SourceType: "distill", SourceTaskID: task.ID, SourceRunID: run.ID,
					Kind: kind, Tags: cand.Tags, Title: title, Content: content, EvidenceAnchor: anchor,
					TTLDays: cand.TTLDays, Status: domain.KnowledgeStatusCandidate, Confidence: 0.85, Version: 1,
				})
			}
			if execErr == nil {
				execErr = e.store.WithTransaction(ctx, func(txStore repo.Store) error {
					service := knowledge.NewService(txStore)
					for idx, candidate := range items {
						item, err := service.CreateItem(ctx, candidate)
						if err != nil {
							return fmt.Errorf("落库第 %d 条候选经验失败: %w", idx+1, err)
						}
						if item.Status == domain.KnowledgeStatusCandidate && item.SourceRunID == run.ID && !seen[item.ID] {
							createdIDs = append(createdIDs, item.ID)
							seen[item.ID] = true
						}
					}
					return nil
				})
			}
			if execErr != nil {
				attempt.Status = domain.NodeStatusFailed
				attempt.ErrorMessage = execErr.Error()
				act.Status = domain.NodeStatusFailed
			} else {
				artBytes, _ := json.Marshal(map[string]any{
					"candidateCount": len(createdIDs),
					"candidateIds":   createdIDs,
				})
				attempt.ArtifactsJSON = string(artBytes)
				attempt.Status = domain.NodeStatusSucceeded
				act.Status = domain.NodeStatusSucceeded
			}
		}
	}

	wCtx, wCancel := boundedWriteCtx(ctx)
	defer wCancel()

	act.UpdatedAt = finished
	_ = e.store.UpdateNodeAttempt(wCtx, attempt)
	_ = e.store.UpdateNodeActivation(wCtx, act)

	candCount := parseDistillCandidateCount(attempt)
	if attempt.Status == domain.NodeStatusSucceeded {
		e.emitRunSystemEvent(wCtx, run.ID, attempt.ID, map[string]any{
			"event":          "distill_finished",
			"status":         "succeeded",
			"candidateCount": candCount,
			"message":        fmt.Sprintf("知识沉淀完成，生成 %d 条候选经验", candCount),
		})
		if candCount > 0 {
			e.notifyEntityChanged("knowledge", run.ID, run.ProjectID, "created")
		}
	} else {
		e.emitRunSystemEvent(wCtx, run.ID, attempt.ID, map[string]any{
			"event":   "distill_finished",
			"status":  "failed",
			"error":   attempt.ErrorMessage,
			"message": "知识沉淀失败（不影响已验收结果）：" + attempt.ErrorMessage,
		})
	}
	e.notifyEntityChanged("run", run.ID, run.ProjectID, "updated")
	return attempt, execErr
}

func (e *Engine) loadDistillContextSummary(ctx context.Context, taskID, runID string) string {
	var b strings.Builder
	receipts, _ := e.store.ListDeliveryReceiptsByTask(ctx, taskID)
	for _, r := range receipts {
		if r.RunID == runID && !r.Stale {
			b.WriteString("## 本次已验收交付摘要\n")
			if r.ReviewSummary != "" {
				fmt.Fprintf(&b, "- 总结：%s\n", r.ReviewSummary)
			}
			if len(r.ChangeScope) > 0 {
				fmt.Fprintf(&b, "- 变更文件：%s\n", strings.Join(r.ChangeScope, ", "))
			}
			if len(r.FoundButUntouched) > 0 {
				fmt.Fprintf(&b, "- 顺带发现但未修改：%s\n", strings.Join(r.FoundButUntouched, "; "))
			}
			if r.HeadCommit != "" {
				fmt.Fprintf(&b, "- 代码快照：%s\n", runtime.FormatSnapshotShort(r.HeadCommit))
			}
			b.WriteString("\n")
			break
		}
	}
	decisions, _ := e.store.ListAcceptanceDecisionsByTask(ctx, taskID)
	var rejectReasons []string
	for _, d := range decisions {
		if d.RunID == runID && d.Outcome == domain.AcceptanceOutcomeRejected && strings.TrimSpace(d.Reason) != "" {
			rejectReasons = append(rejectReasons, strings.TrimSpace(d.Reason))
		}
	}
	if len(rejectReasons) > 0 {
		b.WriteString("## 过程中发生的人工打回返工原因（高价值避坑信号）\n")
		for _, rr := range rejectReasons {
			fmt.Fprintf(&b, "- %s\n", rr)
		}
		b.WriteString("\n")
	}
	return b.String()
}

const knowledgeToolGuidance = "按需调用 search_knowledge 检索，再用 read_knowledge 展开正文。\n引用知识时注明条目 ID。\n发现过时、冲突或无关知识时调用 flag_knowledge。\n\n"

func buildDistillPrompt(task domain.Task, run domain.Run, node domain.WorkflowNodeSpec, deliverySummary, override string) (string, runtime.PromptBreakdown) {
	var b strings.Builder
	b.WriteString(knowledgeToolGuidance)
	fmt.Fprintf(&b, "# 交付后知识与经验蒸馏：%s（口径 v%d）\n\n", task.Title, task.AgreementVersion)
	if task.Agreement.Summary != "" {
		fmt.Fprintf(&b, "## 需求目标\n%s\n\n", task.Agreement.Summary)
	}
	if deliverySummary != "" {
		b.WriteString(deliverySummary)
	}
	taskEnd := b.Len()
	if strings.TrimSpace(node.PromptTemplate) != "" {
		fmt.Fprintf(&b, "## 附加指导\n%s\n\n", strings.TrimSpace(node.PromptTemplate))
	}
	if strings.TrimSpace(override) != "" {
		fmt.Fprintf(&b, "## 本轮手动补充\n%s\n\n", strings.TrimSpace(override))
	}
	b.WriteString(`### 执行要求
1. 仅只读回顾本次交付过程中沉淀的架构约束、易踩坑点或返工教训，**严禁修改任何代码或无依据臆造**。
2. 宁缺毋滥：若确实存在可复用的高信号经验，提炼 **0 到 2 条**候选经验（kind 取值 product / solution / technical / convention / pitfall / reference），每条必须附带具体的文件路径/测试/提交等 ` + "`evidence_anchor`" + `；无明显新经验时 ` + "`candidates`" + ` 传空数组 ` + "`[]`" + `。
3. 调用 ` + "`submit_distill_result`" + ` 提交 ` + "`verdict: \"pass\"`" + ` 与 ` + "`candidates`" + `。
`)
	_ = run
	return nodePromptSections(b.String(), taskEnd, taskEnd)
}

// StartNodeAsync acquires the per-Run lock synchronously and launches ExecuteNode in a background goroutine.
func (e *Engine) StartNodeAsync(in ExecuteNodeInput) error {
	ctx := WithPreferredMemberID(context.Background(), in.PreferredMemberID)
	if err := e.acquireRunLock(in.RunID, &ctx); err != nil {
		return err
	}
	ctx, cancel := newRunContext(ctx, defaultRunSafetyTimeout)
	e.registerRunCancel(in.RunID, cancel)
	go func() {
		defer e.releaseRunLock(in.RunID)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("panic in StartNodeAsync", "runId", in.RunID, "nodeKey", in.NodeKey, "panic", r)
			}
		}()
		defer cancel(nil)
		if _, err := e.executeNodeLocked(ctx, in); err != nil {
			slog.Warn("async node execution finished with error", "runId", in.RunID, "nodeKey", in.NodeKey, "err", err)
		}
	}()
	return nil
}

// StartRetryAsync acquires the per-Run lock synchronously and launches RetryNode in a background goroutine.
func (e *Engine) StartRetryAsync(in RetryNodeInput) error {
	ctx := WithPreferredMemberID(context.Background(), in.PreferredMemberID)
	if err := e.acquireRunLock(in.RunID, &ctx); err != nil {
		return err
	}
	ctx, cancel := newRunContext(ctx, defaultRunSafetyTimeout)
	e.registerRunCancel(in.RunID, cancel)
	go func() {
		defer e.releaseRunLock(in.RunID)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("panic in StartRetryAsync", "runId", in.RunID, "nodeKey", in.NodeKey, "panic", r)
			}
		}()
		defer cancel(nil)
		if _, err := e.retryNodeLocked(ctx, in); err != nil {
			slog.Warn("async node retry finished with error", "runId", in.RunID, "nodeKey", in.NodeKey, "err", err)
		}
	}()
	return nil
}

// RetryMode determines whether retry affects only the target node or replays downstream.
type RetryMode string

const (
	RetryModeSingle     RetryMode = "retry_single"
	RetryModeReplayFrom RetryMode = "replay_from"
)

// RetryNodeInput specifies single-node flexible retry or cascade replay parameters.
type RetryNodeInput struct {
	PreferredMemberID string            `json:"-"`
	RunID             string            `json:"runId"`
	NodeKey           string            `json:"nodeKey"`
	Mode              RetryMode         `json:"mode"` // retry_single | replay_from
	ModelAlias        string            `json:"modelAlias,omitempty"`
	ModelOverride     *domain.ModelSpec `json:"modelOverride,omitempty"`
	PromptOverride    string            `json:"promptOverride,omitempty"`
	NewHeadCommit     string            `json:"newHeadCommit,omitempty"`
	Async             bool              `json:"async,omitempty"`
}

// RetryNode executes a target node again while keeping all historical attempts intact.
// When headCommit changes or replay_from is requested, downstream attempts and prior receipts
// are preserved for inspection and marked stale.
func (e *Engine) RetryNode(ctx context.Context, in RetryNodeInput) (domain.NodeAttempt, error) {
	if err := e.acquireRunLock(in.RunID, &ctx); err != nil {
		return domain.NodeAttempt{}, err
	}
	defer e.releaseRunLock(in.RunID)
	return e.retryNodeLocked(ctx, in)
}

func (e *Engine) retryNodeLocked(ctx context.Context, in RetryNodeInput) (domain.NodeAttempt, error) {
	run, err := e.store.GetRun(ctx, in.RunID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	if run.IsHumanTakeoverActive() {
		return domain.NodeAttempt{}, ErrHumanTakeoverActive
	}
	mode := in.Mode
	if mode == "" {
		mode = RetryModeSingle
	}
	if in.NodeKey == "distill" {
		spec, _ := run.TemplateSnapshot.NodeByKey("distill")
		return e.executeDistillLocked(ctx, run, spec, ExecuteNodeInput{
			RunID:          in.RunID,
			NodeKey:        "distill",
			TriggeredBy:    string(mode),
			ModelAlias:     in.ModelAlias,
			ModelOverride:  in.ModelOverride,
			PromptOverride: in.PromptOverride,
			HeadCommit:     in.NewHeadCommit,
		})
	}
	flow := run.EffectiveFlow()
	downstream := run.TemplateSnapshot.DownstreamKeys(in.NodeKey)

	contentChanged := false
	if in.NewHeadCommit != "" && in.NewHeadCommit != run.CurrentHeadCommit {
		in.NewHeadCommit = withSnapshotTree(ctx, run, run.WorkspacePath, in.NewHeadCommit)
		contentChanged = !sameWorkspaceContent(ctx, run, run.WorkspacePath, in.NewHeadCommit, run.CurrentHeadCommit)
		run.CurrentHeadCommit = in.NewHeadCommit
		run.UpdatedAt = time.Now().UTC()
		if err := e.store.UpdateRun(ctx, run); err != nil {
			return domain.NodeAttempt{}, err
		}
	}
	if contentChanged {
		task, err := e.store.GetTask(ctx, run.TaskID)
		if err == nil {
			reason := fmt.Sprintf("代码提交已推进至 %s，旧证据需补齐后才可验收", shortCommit(in.NewHeadCommit))
			_ = e.store.MarkAttemptsStale(ctx, run.ID, downstream, reason)
			_ = e.store.MarkDeliveryReceiptsStale(ctx, task.ID, task.AgreementVersion, in.NewHeadCommit, reason)
		}
	} else if mode == RetryModeReplayFrom && len(downstream) > 0 {
		reason := fmt.Sprintf("上游节点 %s 已触发级联重跑（replay_from）", in.NodeKey)
		_ = e.store.MarkAttemptsStale(ctx, run.ID, downstream, reason)
		markRunReceiptsStale(ctx, e.store, run.ID, run.TaskID, reason)
	}

	// Map legacy NodeKey retries onto clean 2-layer L1/L2 stage or step calls.
	sk := domain.StageKey(in.NodeKey)
	if domain.SupportsStageSOP(sk) && flow.HasStage(sk) {
		sop := e.ResolveStageSOP(ctx, run.ProjectID, sk, run.TemplateSnapshot)
		var actID string
		var forceNew bool
		if sk == domain.StageImplement {
			// Retrying the implement macro stage re-runs its SOP from the primary step and publishes a receipt.
			forceNew = true
			if in.NewHeadCommit == "" {
				// Keep history clean on rework/retry at implement stage level.
				markRunReceiptsStale(ctx, e.store, run.ID, run.TaskID, "开发实现阶段已重新执行，旧回执已标为 stale")
			}
		} else {
			if act, ok := e.latestStageActivation(ctx, run.ID, sk); ok {
				actID = act.ID
			}
		}
		action := StageActionReplayFromStep
		return e.runStageLocked(ctx, RunStageInput{
			RunID:              in.RunID,
			StageKey:           sk,
			ActivationID:       actID,
			ForceNewActivation: forceNew,
			TriggeredBy:        string(mode),
			Action:             action,
			TargetStepKey:      sop.PrimaryAgentStepKey(),
			ModelAlias:         in.ModelAlias,
			ModelOverride:      in.ModelOverride,
			PromptOverride:     in.PromptOverride,
		})
	}

	// Step-level fallback for legacy keys like "check", "review", or custom step keys.
	targetStage := domain.StageImplement
	for _, candidate := range domain.SOPSupportedStages() {
		sop := e.ResolveStageSOP(ctx, run.ProjectID, candidate, run.TemplateSnapshot)
		if _, found := sop.StepByKey(in.NodeKey); found {
			targetStage = candidate
			break
		}
	}
	var actID string
	if act, ok := e.latestStageActivation(ctx, run.ID, targetStage); ok {
		actID = act.ID
	}
	return e.runStageLocked(ctx, RunStageInput{
		RunID:          in.RunID,
		StageKey:       targetStage,
		ActivationID:   actID,
		TriggeredBy:    string(mode),
		Action:         StageActionReplayFromStep,
		TargetStepKey:  in.NodeKey,
		ModelAlias:     in.ModelAlias,
		ModelOverride:  in.ModelOverride,
		PromptOverride: in.PromptOverride,
	})
}

// UpdateAgreementInput modifies a Task's frozen WorkAgreement, bumping agreementVersion
// and automatically marking prior attempts and DeliveryReceipts as stale.
type UpdateAgreementInput struct {
	ReplaceSnapshot    bool                         `json:"-"`
	TaskID             string                       `json:"taskId"`
	Summary            string                       `json:"summary,omitempty"`
	SpecMarkdown       string                       `json:"specMarkdown,omitempty"`
	UserStories        []string                     `json:"userStories,omitempty"`
	AddACs             []domain.AcceptanceCriterion `json:"addAcs,omitempty"`
	ReplaceACs         []domain.AcceptanceCriterion `json:"replaceAcs,omitempty"`
	ConfirmAllACs      bool                         `json:"confirmAllAcs,omitempty"`
	ConfirmOriginalACs bool                         `json:"confirmOriginalAcs,omitempty"`
	ConfirmedACIDs     []string                     `json:"confirmedAcIds,omitempty"`
	AddDecisions       []domain.DecisionRecord      `json:"addDecisions,omitempty"`
	Scope              []string                     `json:"scope,omitempty"`
	OutOfScope         []string                     `json:"outOfScope,omitempty"`
	OpenAssumptions    []string                     `json:"openAssumptions,omitempty"`
	UpstreamSamples    []string                     `json:"upstreamSamples,omitempty"`
	SourceNodeKey      string                       `json:"-"`
	SourceAttemptID    string                       `json:"-"`
}

// UpdateAgreement bumps Task.AgreementVersion and marks stale attempts & delivery receipts
// so outdated evidence can never silently pass business acceptance.
func (e *Engine) UpdateAgreement(ctx context.Context, in UpdateAgreementInput) (domain.Task, error) {
	var task domain.Task
	err := e.store.WithTransaction(ctx, func(tx repo.Store) error {
		var err error
		task, err = updateAgreement(ctx, tx, in)
		return err
	})
	return task, err
}

func updateAgreement(ctx context.Context, tx repo.Store, in UpdateAgreementInput) (domain.Task, error) {
	task, err := tx.GetTaskForUpdate(ctx, in.TaskID)
	if err != nil {
		return domain.Task{}, err
	}
	now := time.Now().UTC()
	nextVersion := task.AgreementVersion + 1
	task.AgreementVersion = nextVersion
	task.Agreement.Version = nextVersion
	task.Agreement.UpdatedAt = now
	if in.ReplaceSnapshot || in.Summary != "" {
		task.Agreement.Summary = in.Summary
	}
	if in.ReplaceSnapshot || strings.TrimSpace(in.SpecMarkdown) != "" {
		task.Agreement.SpecMarkdown = strings.TrimSpace(in.SpecMarkdown)
	}
	if in.ReplaceSnapshot || len(in.UserStories) > 0 {
		task.Agreement.UserStories = in.UserStories
	}
	if in.ReplaceSnapshot || len(in.Scope) > 0 {
		task.Agreement.Scope = in.Scope
	}
	if in.ReplaceSnapshot || len(in.OutOfScope) > 0 {
		task.Agreement.OutOfScope = in.OutOfScope
	}
	if in.ReplaceSnapshot || len(in.OpenAssumptions) > 0 {
		task.Agreement.OpenAssumptions = in.OpenAssumptions
	}
	if in.ReplaceSnapshot || len(in.UpstreamSamples) > 0 {
		task.Agreement.UpstreamSamples = in.UpstreamSamples
	}
	if in.ReplaceSnapshot || len(in.ReplaceACs) > 0 {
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
		existingIdx := make(map[string]int, len(task.Agreement.Decisions))
		for i, existing := range task.Agreement.Decisions {
			key := strings.TrimSpace(existing.Prompt)
			if key != "" {
				existingIdx[key] = i
			}
		}
		for _, d := range in.AddDecisions {
			key := strings.TrimSpace(d.Prompt)
			if key == "" {
				continue
			}
			if idx, ok := existingIdx[key]; ok {
				task.Agreement.Decisions[idx] = d
			} else {
				existingIdx[key] = len(task.Agreement.Decisions)
				task.Agreement.Decisions = append(task.Agreement.Decisions, d)
			}
		}
	}
	task.UpdatedAt = now
	if err := tx.UpdateTask(ctx, task); err != nil {
		return domain.Task{}, err
	}

	reason := fmt.Sprintf("工作约定已升级至 v%d，旧口径证据已标记为 stale", nextVersion)
	runs, err := tx.ListRunsByTask(ctx, task.ID)
	if err != nil {
		return domain.Task{}, err
	}
	invalidated, err := tx.MarkOlderAttemptsStale(ctx, task.ID, nextVersion, in.SourceAttemptID, reason)
	if err != nil {
		return domain.Task{}, err
	}
	for _, r := range runs {
		if err := tx.ResetCompletedPlanNodes(ctx, r.ID, reason); err != nil {
			return domain.Task{}, err
		}
	}
	receipts, err := tx.ListDeliveryReceiptsByTask(ctx, task.ID)
	if err != nil {
		return domain.Task{}, err
	}
	for _, rc := range receipts {
		if !rc.Stale && rc.AgreementVersion < nextVersion {
			rc.Stale, rc.StaleReason = true, reason
			if err := tx.UpdateDeliveryReceipt(ctx, rc); err != nil {
				return domain.Task{}, err
			}
			invalidated = true
		}
	}
	if invalidated || in.SourceNodeKey == "" {
		if err := tx.AppendBreakpointEvent(ctx, domain.BreakpointEvent{
			ID:        uuid.NewString(),
			TaskID:    task.ID,
			Kind:      domain.BreakpointStaleEvidence,
			Summary:   fmt.Sprintf("工作约定升级至 v%d，旧证据自动标灰（stale）", nextVersion),
			Detail:    reason,
			CreatedAt: now,
		}); err != nil {
			return domain.Task{}, err
		}
	}

	return task, nil
}

// ResolveHumanGateInput submits human answers to a pending DecisionCard.
type ResolveHumanGateInput struct {
	ActorUserID    string                       `json:"-"`
	GateID         string                       `json:"gateId"`
	Answers        map[string]string            `json:"answers"`
	AddACs         []domain.AcceptanceCriterion `json:"addAcs,omitempty"`
	ConfirmedACIDs []string                     `json:"confirmedAcIds,omitempty"`
}

// ResolveHumanGate records human answers, freezes them into Task.Agreement (bumping AgreementVersion),
// enforces stage verification gates (e.g. plan review/check must pass before approval), and wakes the paused Run.
func (e *Engine) ResolveHumanGate(ctx context.Context, in ResolveHumanGateInput) (domain.HumanGate, error) {
	initialGate, err := e.store.GetHumanGate(ctx, in.GateID)
	if err != nil {
		return domain.HumanGate{}, err
	}
	if initialGate.NodeKey == "clarify" || initialGate.NodeKey == "plan" {
		_, err := e.confirmAlignment(ctx, ConfirmStageInput{
			RunID: initialGate.RunID, NodeKey: initialGate.NodeKey, ExpectedAttemptID: initialGate.AttemptID,
			ConfirmedACIDs: in.ConfirmedACIDs, AddACs: in.AddACs, ActorUserID: in.ActorUserID,
		}, &initialGate, in.Answers)
		if err != nil {
			return domain.HumanGate{}, err
		}
		return initialGate, nil
	}
	if initialGate.RunID != "" {
		if err := e.acquireRunLock(initialGate.RunID, &ctx); err != nil {
			return domain.HumanGate{}, err
		}
		defer e.releaseRunLock(initialGate.RunID)
	}

	gate, err := e.store.GetHumanGate(ctx, in.GateID)
	if err != nil {
		return domain.HumanGate{}, err
	}
	if gate.Status != domain.HumanGatePending {
		return gate, fmt.Errorf("human gate %s is already %s", gate.ID, gate.Status)
	}

	run, err := e.store.GetRun(ctx, gate.RunID)
	if err != nil {
		return domain.HumanGate{}, err
	}
	if run.IsHumanTakeoverActive() {
		return domain.HumanGate{}, ErrHumanTakeoverActive
	}
	task, err := e.store.GetTask(ctx, gate.TaskID)
	if err != nil {
		return domain.HumanGate{}, err
	}
	now := time.Now().UTC()
	for i := range gate.Questions {
		q := &gate.Questions[i]
		if ans, ok := in.Answers[q.ID]; ok {
			q.Answer = strings.TrimSpace(ans)
		}
		if q.Required && strings.TrimSpace(q.Answer) == "" {
			return gate, fmt.Errorf("required question %q must be answered", q.ID)
		}
	}
	if err := e.store.WithTransaction(ctx, func(tx repo.Store) error {
		fresh, err := tx.GetTask(ctx, task.ID)
		if err != nil {
			return err
		}
		if fresh.AgreementVersion != task.AgreementVersion {
			return ErrStageConflict
		}
		current, err := tx.GetHumanGate(ctx, gate.ID)
		if err != nil {
			return err
		}
		if current.Status != domain.HumanGatePending {
			return ErrStageConflict
		}
		gate.Status = domain.HumanGateResolved
		gate.ResolvedAt = &now
		gate.ResolvedBy = in.ActorUserID
		if err := tx.UpdateHumanGate(ctx, gate); err != nil {
			return err
		}

		run.Status, run.UpdatedAt = domain.RunStatusPending, now
		if err := tx.UpdateRun(ctx, run); err != nil {
			return err
		}
		if gate.AttemptID != "" {
			att, err := tx.GetNodeAttempt(ctx, gate.AttemptID)
			if err != nil {
				return err
			}
			att.Status, att.Stale, att.StaleReason = domain.NodeStatusSucceeded, false, ""
			if err := tx.UpdateNodeAttempt(ctx, att); err != nil {
				return err
			}
			act, err := tx.GetNodeActivation(ctx, att.ActivationID)
			if err != nil {
				return err
			}
			act.Status, act.UpdatedAt = domain.NodeStatusSucceeded, now
			if err := tx.UpdateNodeActivation(ctx, act); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return domain.HumanGate{}, err
	}
	e.emitRunSystemEvent(ctx, run.ID, gate.AttemptID, map[string]any{"event": "human_gate_resolved", "gateId": gate.ID, "nodeKey": gate.NodeKey, "message": "人工拍板已提交"})
	return gate, nil
}

// DecideAcceptanceInput records an explicit business acceptance or rejection with reason.
type DecideAcceptanceInput struct {
	ConfirmedManualItems  []string                 `json:"confirmedManualItems,omitempty"`
	ConfirmAllManualItems bool                     `json:"confirmAllManualItems,omitempty"`
	ActorUserID           string                   `json:"-"`
	TaskID                string                   `json:"taskId"`
	DeliveryReceiptID     string                   `json:"deliveryReceiptId"`
	Outcome               domain.AcceptanceOutcome `json:"outcome"` // accepted | rejected
	Reason                string                   `json:"reason,omitempty"`
	TargetReworkNode      string                   `json:"targetReworkNode,omitempty"`
	ReworkNodeKeys        []string                 `json:"reworkNodeKeys,omitempty"`
	DecidedBy             string                   `json:"decidedBy,omitempty"`
	ConfirmedACIDs        []string                 `json:"confirmedAcIds,omitempty"`
	ConfirmAllACs         bool                     `json:"confirmAllAcs,omitempty"`
	AutoStartRework       bool                     `json:"autoStartRework,omitempty"`
}

func receiptConfirmations(items, selections []string, all bool) ([]string, map[string]bool) {
	selected := make(map[string]bool, len(selections))
	for _, item := range selections {
		selected[strings.TrimSpace(item)] = true
	}
	result := make([]string, 0, len(items))
	set := make(map[string]bool)
	for _, item := range items {
		key := strings.TrimSpace(item)
		if key != "" && !set[key] && (all || selected[key]) {
			result = append(result, key)
			set[key] = true
		}
	}
	return result, set
}

// DecideAcceptance enforces evidence freshness (including real-time git working tree snapshot check),
// prevents duplicate verdicts on the same receipt, and completes or routes rework.
func (e *Engine) DecideAcceptance(ctx context.Context, in DecideAcceptanceInput) (domain.AcceptanceDecision, error) {
	initialReceipt, err := e.store.GetDeliveryReceipt(ctx, in.DeliveryReceiptID)
	if err != nil {
		return domain.AcceptanceDecision{}, err
	}
	if err := e.acquireRunLock(initialReceipt.RunID, &ctx); err != nil {
		return domain.AcceptanceDecision{}, err
	}
	releaseLockOnReturn := true
	defer func() {
		if releaseLockOnReturn {
			e.releaseRunLock(initialReceipt.RunID)
		}
	}()

	task, err := e.store.GetTask(ctx, in.TaskID)
	if err != nil {
		return domain.AcceptanceDecision{}, err
	}
	if task.Status == domain.TaskStatusAccepted {
		return domain.AcceptanceDecision{}, fmt.Errorf("任务已验收通过，不能重复裁决")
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
	if run.IsHumanTakeoverActive() {
		return domain.AcceptanceDecision{}, ErrHumanTakeoverActive
	}

	now := time.Now().UTC()
	if in.Outcome == domain.AcceptanceOutcomeAccepted {
		originalReceipt := receipt
		receipt = receiptForComparison(ctx, run, receipt)
		// Real-time git workspace snapshot check at the exact moment of clicking "Accept":
		// detects manual edits in IDE or untracked files added after review!
		effectiveHead := run.CurrentHeadCommit
		primaryDir := run.WorkspacePath
		if len(receipt.RepoSnapshots) > 0 {
			proj, err := e.store.GetProject(ctx, run.ProjectID)
			if err != nil {
				return domain.AcceptanceDecision{}, err
			}
			if rw, ok := run.RepoWorkspaces[receiptHeadRepo(proj, run, receipt.RepoSnapshots)]; ok && projectContainer(proj, run) {
				primaryDir = rw.WorkspacePath
			}
		}
		snap, snapErr := e.workspace(run).Snapshot(ctx, primaryDir)
		if run.RunnerID != "" && snapErr != nil {
			return domain.AcceptanceDecision{}, fmt.Errorf("读取执行机验收快照: %w", snapErr)
		}
		if receipt.HeadCommit != "" && run.WorkspacePath != "" && (snapErr != nil || !snap.IsGitRepo || snap.Token == "") {
			receipt.Stale = true
			receipt.StaleReason = "当前代码快照无法读取或工作区不可用，请检查工作区并重新验证后再验收"

		}
		if snapErr == nil && snap.IsGitRepo && snap.Token != "" {
			effectiveHead = snap.Token
			if stale, staleReason := receipt.EvaluateStale(task.AgreementVersion, snap.Token); stale && !receipt.Stale {
				receipt.Stale = true
				receipt.StaleReason = staleReason
				run.CurrentHeadCommit = snap.Token
				run.UpdatedAt = now

			}
		}
		if len(receipt.RepoSnapshots) > 0 || len(run.RepoWorkspaces) > 0 {
			proj, pErr := e.store.GetProject(ctx, run.ProjectID)
			if pErr != nil {
				return domain.AcceptanceDecision{}, pErr
			}
			liveSnaps, err := e.captureRunRepoSnapshots(ctx, proj, run)
			if err != nil {
				return domain.AcceptanceDecision{}, err
			}
			if stale, reason := receipt.EvaluateRepoSnapshotsStale(liveSnaps); stale && !receipt.Stale {
				receipt.Stale = true
				receipt.StaleReason = reason

				for k, tok := range liveSnaps {
					if rw, ok := run.RepoWorkspaces[k]; ok {
						rw.HeadCommit = tok
						run.RepoWorkspaces[k] = rw
					}
				}
				run.CurrentHeadCommit = effectiveHead
				run.UpdatedAt = now

			}
		}

		if receipt.Stale {
			if err := e.store.WithTransaction(ctx, func(tx repo.Store) error {
				originalReceipt.Stale, originalReceipt.StaleReason = true, receipt.StaleReason
				if err := tx.UpdateDeliveryReceipt(ctx, originalReceipt); err != nil {
					return err
				}
				return tx.UpdateRun(ctx, run)
			}); err != nil {
				return domain.AcceptanceDecision{}, err
			}
			return domain.AcceptanceDecision{}, fmt.Errorf("%w: %s", ErrStaleReceipt, receipt.StaleReason)
		}
		var pendingIDs []string
		for _, ac := range receipt.ACCoverage {
			if ac.Status == domain.ACStatusPendingVerification {
				pendingIDs = append(pendingIDs, ac.ACID)
			}
		}
		confirmedACs, acSet := receiptConfirmations(pendingIDs, in.ConfirmedACIDs, in.ConfirmAllACs)
		confirmedManual, manualSet := receiptConfirmations(receipt.ManualConfirmItems, in.ConfirmedManualItems, in.ConfirmAllManualItems)
		if ok, reason := receipt.CanAcceptWithConfirmations(task, effectiveHead, acSet, manualSet); !ok {
			return domain.AcceptanceDecision{}, fmt.Errorf("%w: %s", ErrStaleReceipt, reason)
		}
		decision := domain.AcceptanceDecision{
			ID:                uuid.NewString(),
			TaskID:            task.ID,
			RunID:             run.ID,
			DeliveryReceiptID: receipt.ID,
			AgreementVersion:  task.AgreementVersion,
			HeadCommit:        effectiveHead,
			Outcome:           domain.AcceptanceOutcomeAccepted,
			ConfirmedACIDs:    confirmedACs, ConfirmedManualItems: confirmedManual,
			Reason:          in.Reason,
			DecidedBy:       in.DecidedBy,
			DecidedByUserID: in.ActorUserID,
			CreatedAt:       now,
		}
		if err := e.store.WithTransaction(ctx, func(tx repo.Store) error {
			current, err := tx.GetTaskForUpdate(ctx, task.ID)
			if err != nil {
				return err
			}
			if current.Status == domain.TaskStatusAccepted {
				return fmt.Errorf("%w: 任务已验收通过", ErrInvalidAdvance)
			}
			currentReceipt, err := tx.GetDeliveryReceipt(ctx, receipt.ID)
			if err != nil {
				return err
			}
			if ok, reason := receiptForComparison(ctx, run, currentReceipt).CanAcceptWithConfirmations(current, effectiveHead, acSet, manualSet); !ok {
				return fmt.Errorf("%w: %s", ErrStaleReceipt, reason)
			}
			task = current
			task.Status, task.AcceptedAt, task.UpdatedAt = domain.TaskStatusAccepted, &now, now
			task.CurrentAssigneeID, task.HandoffNote = "", ""
			if err := tx.CreateAcceptanceDecision(ctx, decision); err != nil {
				return err
			}
			if err := tx.UpdateTask(ctx, task); err != nil {
				return err
			}
			run.Status, run.CompletedAt, run.UpdatedAt = domain.RunStatusCompleted, &now, now
			run.CurrentHeadCommit = effectiveHead
			return tx.UpdateRun(ctx, run)
		}); err != nil {
			return domain.AcceptanceDecision{}, err
		}
		e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
			"event":   "acceptance_passed",
			"message": fmt.Sprintf("业务验收已通过（口径 v%d @ %s）", task.AgreementVersion, runtime.FormatSnapshotShort(effectiveHead)),
		})
		e.notifyEntityChanged("task", task.ID, task.ProjectID, "updated")

		if run.EffectiveFlow().DistillAfterAccept {
			releaseLockOnReturn = false
			bgCtx, cancel := newRunContext(ctx, defaultRunSafetyTimeout)
			e.registerRunCancel(run.ID, cancel)
			go e.runDistillInBackgroundLocked(bgCtx, cancel, run.ID)
		}
		return decision, nil
	}

	if in.Outcome == domain.AcceptanceOutcomeRejected {
		if receipt.Stale {
			return domain.AcceptanceDecision{}, fmt.Errorf("%w: 该回执已过期或已退回，不能重复裁决", ErrStaleReceipt)
		}
		if strings.TrimSpace(in.Reason) == "" {
			return domain.AcceptanceDecision{}, fmt.Errorf("rejection reason is required")
		}
		targetNode := strings.TrimSpace(in.TargetReworkNode)
		if targetNode == "" || targetNode == "check" || targetNode == "review" {
			targetNode = string(domain.StageImplement)
		}
		targetStage := domain.StageKey(targetNode)
		flow := run.EffectiveFlow()
		if !flow.HasStage(targetStage) || targetStage == domain.StageAccept {
			return domain.AcceptanceDecision{}, fmt.Errorf("invalid target rework stage %q", targetNode)
		}

		// Compute next round properly across L1 StageActivations.
		var previous domain.NodeActivation
		nextRound := 1
		acts, err := e.store.ListNodeActivations(ctx, run.ID)
		if err != nil {
			return domain.AcceptanceDecision{}, err
		}
		for _, a := range acts {
			if a.EffectiveStageKey() == targetStage && a.Round >= nextRound {
				nextRound = a.Round + 1
				previous = a
			}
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
			TargetReworkNode:  string(targetStage),
			DecidedBy:         in.DecidedBy,
			DecidedByUserID:   in.ActorUserID,
			CreatedAt:         now,
		}
		proj, err := e.store.GetProject(ctx, task.ProjectID)
		if err != nil {
			return domain.AcceptanceDecision{}, err
		}
		reason := "业务验收已退回返工：" + decision.Reason

		// Create pending round+1 StageActivation; preserve ExecutionPlan & unaffected sibling packages when reworkNodeKeys is targeted.
		reworkAct := domain.NodeActivation{
			ID:            uuid.NewString(),
			RunID:         run.ID,
			NodeKey:       string(targetStage),
			StageKey:      targetStage,
			BranchKey:     "main",
			WorkspacePath: run.WorkspacePath,
			Round:         nextRound,
			Status:        domain.NodeStatusPending,
			TriggeredBy:   "acceptance_reject",
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		var prevImplAct *domain.NodeActivation
		if targetStage == domain.StageImplement {
			if prev := previous; prev.ExecutionPlan != nil && len(prev.ExecutionPlan.Nodes) > 0 {
				prevImplAct = &prev
				reworkAct.ExecutionPlan = prev.ExecutionPlan
				reworkAct.SubSOPSnapshots = prev.SubSOPSnapshots
				if len(in.ReworkNodeKeys) > 0 {
					reworkAct.SOPSnapshot = prev.SOPSnapshot
					reworkAct.HarnessSnapshot = prev.HarnessSnapshot
				}
			}
		}
		var reworkNodes []domain.StagePlanNode

		if prevImplAct != nil && prevImplAct.ExecutionPlan != nil {
			prevPNs, err := e.store.ListStagePlanNodes(ctx, prevImplAct.ID)
			if err != nil {
				return domain.AcceptanceDecision{}, err
			}
			if len(prevPNs) > 0 {
				var affected map[string]bool
				if len(in.ReworkNodeKeys) > 0 {
					affected = computeAffectedPlanNodeKeys(prevPNs, in.ReworkNodeKeys, true)
				} else {
					affected = make(map[string]bool, len(prevPNs))
					for _, pn := range prevPNs {
						affected[pn.NodeKey] = true
					}
				}
				for _, oldPN := range prevPNs {
					if oldPN.ParentNodeKey != "" && affected[oldPN.ParentNodeKey] {
						continue
					}
					if oldPN.NodeKey == domain.SOPKeyFinalGate && len(prevImplAct.SubSOPSnapshots[domain.SOPKeyFinalGate].Steps) == 0 {
						continue
					}
					cloned := domain.StagePlanNode{
						ID:              uuid.NewString(),
						ActivationID:    reworkAct.ID,
						RunID:           run.ID,
						StageKey:        domain.StageImplement,
						NodeKey:         oldPN.NodeKey,
						ParentNodeKey:   oldPN.ParentNodeKey,
						ItemIndex:       oldPN.ItemIndex,
						ItemKey:         oldPN.ItemKey,
						ItemPayloadJSON: oldPN.ItemPayloadJSON,
						Spec:            oldPN.Spec,
						BatchIndex:      oldPN.BatchIndex,
						Status:          domain.PlanNodeStatusPending,
						CreatedAt:       now,
						UpdatedAt:       now,
					}
					if !affected[oldPN.NodeKey] && oldPN.Status == domain.PlanNodeStatusSucceeded {
						cloned.SourcePlanNodeID = oldPN.SourcePlanNodeID
						if cloned.SourcePlanNodeID == "" {
							cloned.SourcePlanNodeID = oldPN.ID
						}
						cloned.Status = domain.PlanNodeStatusSucceeded
						cloned.OutputJSON = oldPN.OutputJSON
						cloned.HumanSignalJSON = oldPN.HumanSignalJSON
						cloned.PassCount = oldPN.PassCount
						cloned.PassHistory = oldPN.PassHistory
						cloned.FinishedAt = &now
					}
					reworkNodes = append(reworkNodes, cloned)
				}
			}
		}

		breakpoint := domain.BreakpointEvent{
			ID:        uuid.NewString(),
			TaskID:    task.ID,
			RunID:     run.ID,
			NodeKey:   string(targetStage),
			Kind:      domain.BreakpointAcceptanceReject,
			Summary:   fmt.Sprintf("业务验收退回至 %s（第 %d 轮）", targetStage, nextRound),
			Detail:    decision.Reason,
			CreatedAt: now,
		}
		var notification *domain.Notification
		if err := e.store.WithTransaction(ctx, func(tx repo.Store) error {
			current, err := tx.GetTaskForUpdate(ctx, task.ID)
			if err != nil {
				return err
			}
			if current.Status == domain.TaskStatusAccepted || current.AgreementVersion != task.AgreementVersion {
				return ErrStaleReceipt
			}
			currentReceipt, err := tx.GetDeliveryReceipt(ctx, receipt.ID)
			if err != nil {
				return err
			}
			if currentReceipt.Stale {
				return ErrStaleReceipt
			}
			task = current
			owner := firstOwner(task.StageOwners[targetStage], proj.DefaultStageOwners[targetStage], task.StageOwners[domain.StageImplement], task.StageOwners[domain.StagePlan])
			if err := validateAssignee(ctx, tx, owner); err != nil {
				return err
			}
			from := task.CurrentAssigneeID
			task.CurrentAssigneeID, task.HandoffNote = owner, reason
			task.Status, task.UpdatedAt = domain.TaskStatusRejected, now
			if err := tx.CreateAcceptanceDecision(ctx, decision); err != nil {
				return err
			}
			if err := tx.UpdateTask(ctx, task); err != nil {
				return err
			}
			notification, err = persistAssignment(ctx, tx, task, from, in.ActorUserID, targetStage, domain.AssignReasonAcceptanceReject, reason)
			if err != nil {
				return err
			}
			run.Status = domain.RunStatusPending
			if in.AutoStartRework {
				run.Status = domain.RunStatusRunning
			}
			run.UpdatedAt = now
			if err := tx.UpdateRun(ctx, run); err != nil {
				return err
			}
			if err := invalidateDownstreamLocked(ctx, tx, run, targetStage, reason, true); err != nil {
				return err
			}
			if err := tx.CreateNodeActivation(ctx, reworkAct); err != nil {
				return err
			}
			for _, node := range reworkNodes {
				if err := tx.CreateStagePlanNode(ctx, node); err != nil {
					return err
				}
			}
			if err := tx.AppendBreakpointEvent(ctx, breakpoint); err != nil {
				return err
			}
			return recordRework(ctx, tx, run, string(targetStage), decision.Reason)
		}); err != nil {
			return domain.AcceptanceDecision{}, err
		}
		e.assignmentCommitted(task, notification)

		e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
			"event":       "acceptance_rejected",
			"targetStage": targetStage,
			"targetNode":  string(targetStage),
			"message":     fmt.Sprintf("业务验收已退回至 %s：%s", domain.StageDisplayName(targetStage), decision.Reason),
		})

		if in.AutoStartRework {
			var convCtx string
			if targetStage == domain.StageClarify || targetStage == domain.StagePlan {
				attempts, _ := e.store.ListNodeAttempts(ctx, run.ID)
				var priorAgent []domain.NodeAttempt
				for _, a := range attempts {
					if a.EffectiveStageKey() == targetStage && (a.StepKind == "" || a.StepKind == domain.StepKindAgent) && a.Status != domain.NodeStatusFailed {
						priorAgent = append(priorAgent, a)
					}
				}
				convCtx = buildConversationContext(priorAgent, string(targetStage))
			}
			reworkIn := RunStageInput{
				RunID:               run.ID,
				StageKey:            targetStage,
				ActivationID:        reworkAct.ID,
				TriggeredBy:         "acceptance_reject",
				Action:              StageActionStart,
				PromptOverride:      fmt.Sprintf("业务验收退回返工意见（最高优先级，必须针对性解决）：\n%s", decision.Reason),
				ConversationContext: convCtx,
			}
			releaseLockOnReturn = false
			bgCtx, cancel := newRunContext(ctx, defaultRunSafetyTimeout)
			e.registerRunCancel(run.ID, cancel)
			go func() {
				defer e.releaseRunLock(run.ID)
				defer func() {
					if r := recover(); r != nil {
						slog.Error("panic in acceptance rework", "runId", run.ID, "target", targetStage, "panic", r)
					}
				}()
				defer cancel(nil)
				if _, execErr := e.runStageLocked(bgCtx, reworkIn); execErr != nil {
					slog.Warn("acceptance rework finished with error", "runId", run.ID, "target", targetStage, "err", execErr)
				}
			}()
		}

		return decision, nil
	}

	return domain.AcceptanceDecision{}, fmt.Errorf("invalid acceptance outcome %q", in.Outcome)
}

func (e *Engine) publishDeliveryReceiptWithReport(
	ctx context.Context,
	store repo.Store,
	proj domain.Project,
	task domain.Task,
	run domain.Run,
	attempt domain.NodeAttempt,
	raw json.RawMessage,
	report *domain.CheckerReport,
	verifiedSnapshots *receiptVerifiedSnapshots,
) error {
	var parsed struct {
		ReviewSummary      string                        `json:"review_summary"`
		Summary            string                        `json:"summary"`
		VerifiableVersion  string                        `json:"verifiable_version"`
		ExperienceEntry    string                        `json:"experience_entry"`
		ACCoverage         []domain.ACVerificationItem   `json:"ac_coverage"`
		SecurityChecks     []domain.SecurityRedlineCheck `json:"security_checks"`
		FoundButUntouched  []string                      `json:"found_but_untouched"`
		ManualConfirmItems []string                      `json:"manual_confirm_items"`
		WaivedReviews      []domain.WaivedReviewRecord   `json:"waived_reviews"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &parsed)
	}

	// For non-DAG single-SOP runs where a review step was waived (possibly followed by another step),
	// collect any active waived review attempts in the same activation so the receipt stays transparent.
	if len(parsed.WaivedReviews) == 0 && attempt.ActivationID != "" {
		attempts, err := store.ListNodeAttempts(ctx, run.ID)
		if err != nil {
			return err
		}
		latestByStep := make(map[string]domain.NodeAttempt)
		var order []string
		for _, a := range attempts {
			if a.ActivationID != attempt.ActivationID || a.Stale {
				continue
			}
			k := a.PlanNodeID + ":" + a.EffectiveStepKey()
			prev, ok := latestByStep[k]
			if !ok {
				order = append(order, k)
				latestByStep[k] = a
			} else if a.AttemptNumber > prev.AttemptNumber || (a.AttemptNumber == prev.AttemptNumber && !a.StartedAt.Before(prev.StartedAt)) {
				latestByStep[k] = a
			}
		}
		for _, k := range order {
			a := latestByStep[k]
			if a.StepKind == domain.StepKindReview && a.GateVerdict == "waived" {
				if wRec, ok := parseWaivedReviewRecord(a, "", "", a.EffectiveStepKey()); ok {
					parsed.WaivedReviews = append(parsed.WaivedReviews, wRec)
				}
				if parsed.ReviewSummary == "" && a.GatePayloadJSON != "" {
					var wp struct {
						ReviewSummary      string                        `json:"review_summary"`
						VerifiableVersion  string                        `json:"verifiable_version"`
						ExperienceEntry    string                        `json:"experience_entry"`
						ACCoverage         []domain.ACVerificationItem   `json:"ac_coverage"`
						SecurityChecks     []domain.SecurityRedlineCheck `json:"security_checks"`
						FoundButUntouched  []string                      `json:"found_but_untouched"`
						ManualConfirmItems []string                      `json:"manual_confirm_items"`
					}
					if json.Unmarshal([]byte(a.GatePayloadJSON), &wp) == nil {
						parsed.ReviewSummary = wp.ReviewSummary
						if parsed.VerifiableVersion == "" {
							parsed.VerifiableVersion = wp.VerifiableVersion
						}
						if parsed.ExperienceEntry == "" {
							parsed.ExperienceEntry = wp.ExperienceEntry
						}
						if len(parsed.ACCoverage) == 0 {
							parsed.ACCoverage = wp.ACCoverage
						}
						if len(parsed.SecurityChecks) == 0 {
							parsed.SecurityChecks = wp.SecurityChecks
						}
						if len(parsed.FoundButUntouched) == 0 {
							parsed.FoundButUntouched = wp.FoundButUntouched
						}
						parsed.ManualConfirmItems = append(parsed.ManualConfirmItems, wp.ManualConfirmItems...)
					}
				}
			}
		}
	}

	// If published from a deterministic check node (no review JSON), inherit summary/untouched/entry
	// from the latest fresh implement agent step so the acceptance receipt stays informative.
	if parsed.ReviewSummary == "" {
		attempts, err := store.ListNodeAttempts(ctx, run.ID)
		if err != nil {
			return err
		}
		for i := len(attempts) - 1; i >= 0; i-- {
			a := attempts[i]
			isImplAgent := a.EffectiveStageKey() == domain.StageImplement && (a.StepKind == domain.StepKindAgent || a.EffectiveStepKey() == "implement")
			if isImplAgent && !a.Stale && a.GatePayloadJSON != "" {
				var implParsed struct {
					Summary           string   `json:"summary"`
					VerifiableVersion string   `json:"verifiable_version"`
					ExperienceEntry   string   `json:"experience_entry"`
					FoundButUntouched []string `json:"found_but_untouched"`
				}
				if json.Unmarshal([]byte(a.GatePayloadJSON), &implParsed) == nil {
					if parsed.Summary == "" {
						parsed.Summary = implParsed.Summary
					}
					if parsed.VerifiableVersion == "" {
						parsed.VerifiableVersion = implParsed.VerifiableVersion
					}
					if parsed.ExperienceEntry == "" {
						parsed.ExperienceEntry = implParsed.ExperienceEntry
					}
					if len(parsed.FoundButUntouched) == 0 {
						parsed.FoundButUntouched = implParsed.FoundButUntouched
					}
				}
				break
			}
		}
	}

	reviewSummary := strings.TrimSpace(parsed.ReviewSummary)
	if reviewSummary == "" {
		if report != nil {
			if strings.TrimSpace(parsed.Summary) != "" {
				reviewSummary = fmt.Sprintf("%s（%s）", strings.TrimSpace(parsed.Summary), summarizeCheckerOneLine(*report))
			} else {
				reviewSummary = summarizeCheckerOneLine(*report)
			}
		} else {
			reviewSummary = strings.TrimSpace(parsed.Summary)
		}
	}

	headCommit := attempt.HeadCommit
	if report != nil && report.HeadCommit != "" {
		headCommit = report.HeadCommit
	}
	if headCommit == "" {
		headCommit = run.CurrentHeadCommit
	}
	var repoSnaps map[string]string
	if verifiedSnapshots != nil {
		repoSnaps = verifiedSnapshots.RepoSnapshots
		headCommit = verifiedSnapshots.HeadCommit
	} else {
		if len(run.RepoWorkspaces) > 0 && run.WorkspacePath != "" {
			if pSnap, pErr := e.workspace(run).Snapshot(ctx, run.WorkspacePath); pErr == nil && pSnap.IsGitRepo && pSnap.Token != "" {
				headCommit = pSnap.Token
			} else {
				headCommit = run.CurrentHeadCommit
			}
		}
		var err error
		repoSnaps, err = e.captureRunRepoSnapshots(ctx, proj, run)
		if err != nil {
			return err
		}
	}
	if headCommit == "" {
		headCommit = repoSnaps[receiptHeadRepo(proj, run, repoSnaps)]
	}

	verifiable := parsed.VerifiableVersion
	if verifiable == "" {
		branch := run.WorktreeBranch
		if branch == "" && len(run.RepoWorkspaces) > 1 {
			branch = "multi-repo"
		} else if branch == "" && len(run.RepoWorkspaces) == 1 {
			for _, rw := range run.RepoWorkspaces {
				if rw.Branch != "" {
					branch = rw.Branch
					break
				}
			}
		}
		if branch == "" {
			branch = "workspace"
		}
		verifiable = strings.TrimSpace(branch + " @ " + runtime.FormatSnapshotShort(headCommit))
	}
	expEntry := parsed.ExperienceEntry
	if expEntry == "" {
		expEntry = proj.PreviewURLTemplate
	}

	// Ensure every current AC appears in coverage; missing ones become pending_verification
	// with deterministic check evidence so the human acceptor can confirm them cleanly.
	byID := make(map[string]domain.ACVerificationItem, len(parsed.ACCoverage))
	for _, c := range parsed.ACCoverage {
		if c.VerifiedInVersion == 0 && c.Status == domain.ACStatusVerified {
			c.VerifiedInVersion = task.AgreementVersion
		}
		byID[c.ACID] = c
	}
	defaultEvidence := ""
	if report != nil && report.Passed {
		defaultEvidence = summarizeCheckerOneLine(*report) + "（待验收人核对确认）"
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
				ACID:     ac.ID,
				Text:     ac.Text,
				Status:   domain.ACStatusPendingVerification,
				Evidence: defaultEvidence,
			})
		}
	}
	if len(coverage) == 0 && len(parsed.ACCoverage) > 0 {
		coverage = parsed.ACCoverage
	}

	// Deterministic backend facts override model self-report so receipts can never fake green checks.
	checkerPassed := true
	var checkerResultsJSON string
	var changeScope []string
	manualSet := make(map[string]bool)
	var manualItems []string
	addManual := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !manualSet[s] {
			manualSet[s] = true
			manualItems = append(manualItems, s)
		}
	}

	if report != nil {
		checkerPassed = report.Passed
		if b, err := json.Marshal(report); err == nil {
			checkerResultsJSON = string(b)
		}
		changeScope = append(changeScope, report.ChangedFiles...)
		for _, m := range report.ManualConfirmItems {
			addManual(m)
		}
	}
	for _, m := range parsed.ManualConfirmItems {
		addManual(m)
	}
	for _, w := range parsed.WaivedReviews {
		target := w.StepName
		if target == "" {
			target = w.StepKey
		}
		if w.PlanNodeKey != "" {
			target = w.PlanNodeKey + "/" + target
		}
		addManual(fmt.Sprintf("人工放行审查 [%s]（遗留 %d 项）：%s", target, len(w.BlockingIssues), w.Reason))
	}

	receipt := domain.DeliveryReceipt{
		ID:                 uuid.NewString(),
		TaskID:             task.ID,
		RunID:              run.ID,
		AttemptID:          attempt.ID,
		AgreementVersion:   task.AgreementVersion,
		HeadCommit:         headCommit,
		RepoSnapshots:      repoSnaps,
		VerifiableVersion:  verifiable,
		ExperienceEntry:    expEntry,
		ReviewSummary:      reviewSummary,
		ChangeScope:        changeScope,
		CheckerResultsJSON: checkerResultsJSON,
		CheckerPassed:      checkerPassed,
		ACCoverage:         coverage,
		SecurityChecks:     parsed.SecurityChecks,
		FoundButUntouched:  parsed.FoundButUntouched,
		ManualConfirmItems: manualItems,
		WaivedReviews:      parsed.WaivedReviews,
		CreatedAt:          time.Now().UTC(),
	}
	return store.CreateDeliveryReceipt(ctx, receipt)
}

func (e *Engine) captureRunRepoSnapshots(ctx context.Context, proj domain.Project, run domain.Run) (map[string]string, error) {
	if run.RunnerID != "" {
		return e.captureStrictRepoSnapshots(ctx, proj, run)
	}
	if len(run.RepoWorkspaces) == 0 {
		return nil, nil
	}
	snaps := make(map[string]string, len(run.RepoWorkspaces)+1)
	var primaryTok string
	if run.WorkspacePath != "" {
		if pSnap, err := e.workspace(run).Snapshot(ctx, run.WorkspacePath); err == nil && pSnap.IsGitRepo && pSnap.Token != "" {
			primaryTok = pSnap.Token
		}
	}
	primaryCovered := false
	for k, rw := range run.RepoWorkspaces {
		if rw.WorkspacePath == "" {
			continue
		}
		if rw.WorkspacePath == run.WorkspacePath && primaryTok != "" {
			snaps[k] = primaryTok
			primaryCovered = true
			continue
		}
		if snap, err := e.workspace(run).Snapshot(ctx, rw.WorkspacePath); err == nil && snap.IsGitRepo && snap.Token != "" {
			snaps[k] = snap.Token
		}
	}
	if primaryTok != "" && !primaryCovered {
		pKey := strings.TrimSpace(proj.PrimaryRepoName())
		if pKey == "" {
			pKey = "primary"
		}
		if _, exists := snaps[pKey]; !exists {
			snaps[pKey] = primaryTok
		}
	}
	if len(snaps) == 0 {
		return nil, nil
	}
	return snaps, nil
}

func writeReworkItems(b *strings.Builder, in ExecuteNodeInput) {
	n := 0
	for _, item := range in.UnresolvedReworkItems {
		if strings.Contains(in.PromptOverride, item) {
			continue
		}
		if n == 0 {
			b.WriteString("\n## 上轮未闭环的返工阻塞项（必须全部修复并自测验证）\n")
			if in.UnresolvedReworkSource != "" {
				fmt.Fprintf(b, "来源：%s\n", in.UnresolvedReworkSource)
			}
		}
		n++
		fmt.Fprintf(b, "%d. %s\n", n, item)
	}
	if len(in.UnresolvedReworkItems) > 0 {
		b.WriteString("\n### 返工修复纪律\n")
		b.WriteString("- 仅修复仍开放的阻塞项，禁止借机重构无关代码；\n")
		b.WriteString("- 若修复必须扩大到新文件或新调用路径，请在 summary 中说明其与阻塞缺陷的直接因果关系；\n")
		b.WriteString("- 若修改既有测试断言，必须说明依据哪条冻结 AC 或项目契约，严禁为通过测试而改弱原有断言；\n")
		b.WriteString("- 若阻塞要求或方案条款与仓库现有测试基建冲突、需擅自新增外部依赖（如修改 package.json/pom.xml），或触及方案「不触碰」红线，严禁硬凑或擅自装包，请直接调用 `submit_implement_result` 设 verdict=\"need_human\" 并在 escalation_reason 写明冲突与建议交负责人仲裁。\n")
	}
}

func buildImplementResumePrompt(task domain.Task, node domain.WorkflowNodeSpec, in ExecuteNodeInput, attemptNum int) (string, runtime.PromptBreakdown) {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s（工作约定 v%d）\n", task.Title, task.AgreementVersion)
	if in.PlanNodeKey != "" || in.PlanNodeSpec != nil {
		title := ""
		if in.PlanNodeSpec != nil {
			title = in.PlanNodeSpec.Title
		}
		fmt.Fprintf(&b, "工作包：%s %s\n", in.PlanNodeKey, title)
	}
	attempt := "上轮编码"
	if attemptNum > 0 {
		attempt = fmt.Sprintf("编码尝试 #%d", attemptNum)
	}
	fmt.Fprintf(&b, "在同一工作区继续%s，保留已有改动，直接增量修复。\n", attempt)
	writeReworkItems(&b, in)
	taskEnd := b.Len()
	if strings.TrimSpace(in.PromptOverride) != "" {
		fmt.Fprintf(&b, "\n## 本轮人工裁决与补充指令（最高优先级）\n%s\n", in.PromptOverride)
	} else if len(in.UnresolvedReworkItems) == 0 {
		b.WriteString("\n对照已批准的施工方案与 AC 重新验证。\n")
	}
	if node.GateTool != "" {
		fmt.Fprintf(&b, "\n仅修改相关代码，完成自测后调用 `%s` 提交结果。", node.GateTool)
	} else {
		b.WriteString("\n仅修改相关代码并完成自测验证。")
	}
	return nodePromptSections(b.String(), taskEnd, taskEnd)
}

func buildReviewResumePrompt(task domain.Task, node domain.WorkflowNodeSpec, in ExecuteNodeInput) string {
	prompt, _ := buildReviewResumePromptWithBreakdown(task, node, in)
	return prompt
}

func buildReviewResumePromptWithBreakdown(task domain.Task, node domain.WorkflowNodeSpec, in ExecuteNodeInput) (string, runtime.PromptBreakdown) {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s（工作约定 v%d）\n", task.Title, task.AgreementVersion)
	if in.PlanNodeKey != "" {
		fmt.Fprintf(&b, "工作包：%s\n", in.PlanNodeKey)
	}
	b.WriteString("继续上轮只读审查，核对本轮修复及其直接引入的严重回归。\n\n")
	taskEnd := b.Len()
	writeReviewEvidence(&b, in)
	evidenceEnd := b.Len()
	b.WriteString("## 本轮复审要求\n")
	b.WriteString("逐项填写 prior_issues_check（issue、status=resolved/unresolved/regressed、evidence）。上轮未解决或复发项继续列入 blocking_items，origin=prior_unresolved。仅将本轮轮间修复直接引入且有改动位置、可达路径和后果证据的 P0/P1 回归列为新增阻塞，origin=inter_round_regression。其余建议放 non_blocking_notes 或 manual_confirm_items。\n")
	b.WriteString("沿用已冻结的 AC 逐项提交 ac_coverage。有实测或源码证据时说明证据，待验证项标 pending_verification。检查回执中的编译通过、测试执行与现场验收分别按实际结果填写。上轮阻塞全部解决且本轮没有 P0/P1 回归时提交 pass。存在未解决阻塞提交 rework，契约或验证条件有争议提交 need_human 并说明原因。\n")
	if strings.TrimSpace(in.PromptOverride) != "" {
		fmt.Fprintf(&b, "\n## 本轮人工裁决与补充指令（最高优先级）\n%s\n", in.PromptOverride)
	}
	if node.GateTool != "" {
		fmt.Fprintf(&b, "\n调用 `%s` 提交本轮结构化审查结果。\n", node.GateTool)
	}
	return nodePromptSections(b.String(), taskEnd, evidenceEnd)
}

func writeReviewEvidence(b *strings.Builder, in ExecuteNodeInput) {
	if len(in.PriorReviewIssues) > 0 {
		fmt.Fprintf(b, "## 上轮审查阻塞项复核清单（来自第 %d 次审查，请逐项核对是否已修复）\n", in.PriorReviewAttemptNum)
		for i, issue := range in.PriorReviewIssues {
			fmt.Fprintf(b, "%d. %s\n", i+1, issue)
		}
		b.WriteString("\n")
	}
	if in.CheckerReport != nil {
		b.WriteString("## 确定性机器自检与增量红线实测报告（客观事实，不可篡改）\n")
		b.WriteString(checker.FormatReceiptMarkdown(*in.CheckerReport))
		b.WriteString("\n")
	}
	switch in.ReviewDiffMode {
	case "inter_round":
		fmt.Fprintf(b, "## 本轮修复变更文件清单（自第 %d 次审查 %s → 当前 %s，共 %d 个文件）\n",
			in.PriorReviewAttemptNum,
			runtime.FormatSnapshotShort(in.PriorReviewHeadCommit),
			runtime.FormatSnapshotShort(in.HeadCommit),
			len(in.ReviewDeltaPaths),
		)
		for _, f := range in.ReviewDeltaPaths {
			fmt.Fprintf(b, "- %s\n", f)
		}
		if len(in.ChangedPaths) > 0 {
			fmt.Fprintf(b, "\n> 本任务相对基线累计触达 %d 个文件；如需核对完整文件或相对任务基线的累计差异，请直接在只读工作区查阅。\n", len(in.ChangedPaths))
		}
		b.WriteString("\n")
		if strings.TrimSpace(in.ReviewDiff) != "" {
			fmt.Fprintf(b, "## 自第 %d 次审查以来的轮间 Git Diff\n```diff\n%s\n```\n\n", in.PriorReviewAttemptNum, in.ReviewDiff)
		}
	case "same_tree":
		fmt.Fprintf(b, "## 自第 %d 次审查以来的轮间变更（代码未变化）\n", in.PriorReviewAttemptNum)
		fmt.Fprintf(b, "当前代码树快照与第 %d 次审查一致（`%s`），本轮无新增代码修改。如基于新测试证据、冻结契约或人工补充说明调整先前裁决，须在 `review_summary` / `prior_issues_check` 中写清改判依据。\n\n",
			in.PriorReviewAttemptNum,
			runtime.FormatSnapshotShort(in.HeadCommit),
		)
		if len(in.ChangedPaths) > 0 {
			b.WriteString("## 实际变更文件清单（相对任务基线累计参考）\n")
			for _, f := range in.ChangedPaths {
				fmt.Fprintf(b, "- %s\n", f)
			}
			b.WriteString("\n")
		}
	case "fallback_cumulative":
		fmt.Fprintf(b, "> 注：第 %d 次审查的代码树快照不可用，以下回退展示本次任务相对基线的累计变更与 Git Diff。\n\n", in.PriorReviewAttemptNum)
		if len(in.ChangedPaths) > 0 {
			b.WriteString("## 实际变更文件清单\n")
			for _, f := range in.ChangedPaths {
				fmt.Fprintf(b, "- %s\n", f)
			}
			b.WriteString("\n")
		}
		if strings.TrimSpace(in.ReviewDiff) != "" {
			fmt.Fprintf(b, "## 本次任务累计 Git Diff\n```diff\n%s\n```\n\n", in.ReviewDiff)
		}
	default:
		if len(in.ChangedPaths) > 0 {
			b.WriteString("## 实际变更文件清单\n")
			for _, f := range in.ChangedPaths {
				fmt.Fprintf(b, "- %s\n", f)
			}
			b.WriteString("\n")
		}
		if strings.TrimSpace(in.ReviewDiff) != "" {
			fmt.Fprintf(b, "## 本次任务真实增量 Git Diff\n```diff\n%s\n```\n\n", in.ReviewDiff)
		}
	}
	if deps := detectChangedManifestPaths(in.ReviewDeltaPaths, in.ChangedPaths); len(deps) > 0 {
		fmt.Fprintf(b, "> ⚠️ **依赖清单变更提醒**：本次变更触及依赖/构建清单（`%s`）；请核对是否经过已批准方案授权，若属为满足测试而擅自引入的新增依赖，请明确标注或提交 `verdict=\"need_human\"` 交负责人裁决。\n\n", strings.Join(deps, "`, `"))
	}
}

func buildNodePrompt(task domain.Task, node domain.WorkflowNodeSpec, sep string, in ExecuteNodeInput) string {
	prompt, _ := buildNodePromptWithBreakdown(task, node, sep, in)
	return prompt
}

func shouldUseWorkPackageBrief(task domain.Task, node domain.WorkflowNodeSpec, in ExecuteNodeInput) bool {
	spec := in.PlanNodeSpec
	if (node.Kind != "implement" && node.Kind != "review") || spec == nil ||
		in.PlanNodeKey == domain.SOPKeyFinalGate || spec.EffectiveSOPKey() == domain.SOPKeyFinalGate {
		return false
	}
	objective := strings.TrimSpace(spec.Objective)
	if objective == "" {
		return false
	}
	return in.PlanNodeCount > 1 || (utf8.RuneCountInString(objective) >= 20 &&
		(len(task.Agreement.ACs) == 0 || len(spec.ACIDs) > 0 || len(spec.Needs) > 0))
}

func writeWorkPackageBrief(b *strings.Builder, task domain.Task, in ExecuteNodeInput) {
	fmt.Fprintf(b, "# 任务：%s（工作约定口径 v%d）\n\n", task.Title, task.AgreementVersion)
	summary := strings.TrimSpace(task.Agreement.Summary)
	if summary == "" {
		for line := range strings.SplitSeq(task.Agreement.SpecMarkdown, "\n") {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
				summary = line
				break
			}
		}
	}
	if summary == "" {
		summary = task.BusinessSymptom
	}
	runes := []rune(strings.Join(strings.Fields(summary), " "))
	if len(runes) > 200 {
		runes = append(runes[:199], '…')
	}
	if len(runes) > 0 {
		fmt.Fprintf(b, "%s\n\n", string(runes))
	}
	if strings.TrimSpace(task.Agreement.SpecMarkdown) == "" {
		writeStructuredRequirements(b, task.Agreement)
	}
	b.WriteString("## 当前工作包简报\n")
	writeWorkPackageDetails(b, in, true)
	b.WriteString("## 本工作包关联验收标准（AC）\n")
	if len(in.PlanNodeSpec.ACIDs) == 0 {
		b.WriteString("本工作包未单独绑定业务验收标准（AC），请严格按上方工作包目标与交付边界完成交付。\n")
	} else {
		byID := make(map[string]domain.AcceptanceCriterion, len(task.Agreement.ACs))
		for _, ac := range task.Agreement.ACs {
			byID[ac.ID] = ac
		}
		for _, id := range in.PlanNodeSpec.ACIDs {
			if ac, ok := byID[id]; ok {
				writeAcceptanceCriterion(b, ac)
			} else {
				fmt.Fprintf(b, "- [%s] 当前口径未找到该验收标准。\n", id)
			}
		}
	}
	b.WriteString("\n")
	writeTaskDecisions(b, task.Agreement.Decisions)
	b.WriteString("如需按需查阅完整产品需求、跨仓技术方案或全量验收标准，请调用 agentplatform-gate 的 read_task_context(section=\"spec\"|\"plan\"|\"acs\"|\"decisions\")。\n")
	b.WriteString(knowledgeToolGuidance)
}

func writeAcceptanceCriterion(b *strings.Builder, ac domain.AcceptanceCriterion) {
	confirmed := "待确认"
	if ac.Confirmed {
		confirmed = "已确认"
	}
	fmt.Fprintf(b, "- [%s] %s（来源=%s，状态=%s，版本=v%d）\n", ac.ID, ac.Text, ac.Source, confirmed, ac.UpdatedInVersion)
}

func writeTaskDecisions(b *strings.Builder, decisions []domain.DecisionRecord) {
	if len(decisions) > 0 {
		b.WriteString("## 已拍板的人类决定（本轮必须遵守，不再重复追问已拍板项）\n")
		for _, d := range decisions {
			fmt.Fprintf(b, "- %s → **%s**\n", d.Prompt, d.Answer)
		}
		b.WriteString("\n")
	}
}

func writeWorkPackageDetails(b *strings.Builder, in ExecuteNodeInput, brief bool) {
	title := in.PlanNodeSpec.Title
	if title == "" {
		title = in.PlanNodeSpec.ID
	}
	fmt.Fprintf(b, "- 工作包：%s（`%s`）\n", title, in.PlanNodeKey)
	if in.PlanNodeSpec.RepoKey != "" {
		fmt.Fprintf(b, "- 目标仓库：`%s`\n", in.PlanNodeSpec.RepoKey)
	}
	if brief && len(in.PlanNodeSpec.Needs) > 0 {
		fmt.Fprintf(b, "- 前置依赖：%s\n", strings.Join(in.PlanNodeSpec.Needs, ", "))
	}
	if !brief && len(in.PlanNodeSpec.ACIDs) > 0 {
		fmt.Fprintf(b, "- 关联 AC：%s\n", strings.Join(in.PlanNodeSpec.ACIDs, ", "))
	}
	if in.PlanNodeSpec.Objective != "" {
		fmt.Fprintf(b, "- 本节点具体目标：\n%s\n", in.PlanNodeSpec.Objective)
	}
	if in.ItemPayloadJSON != "" {
		fmt.Fprintf(b, "- 当前批处理子项输入（索引 #%d）：\n```json\n%s\n```\n", in.ItemIndex, in.ItemPayloadJSON)
	}
	if len(in.UpstreamOutputs) > 0 {
		b.WriteString("- 直接前置工作包产出摘要：\n")
		for depKey, outObj := range in.UpstreamOutputs {
			if raw, err := json.Marshal(outObj); err == nil {
				fmt.Fprintf(b, "  - `%s`: %s\n", depKey, clipText(string(raw), 1500))
			}
		}
	}
	b.WriteString("\n")
}

func writeStructuredRequirements(b *strings.Builder, agreement domain.WorkAgreement) {
	if len(agreement.UserStories) > 0 {
		b.WriteString("## 用户故事\n")
		for _, us := range agreement.UserStories {
			fmt.Fprintf(b, "- %s\n", us)
		}
		b.WriteString("\n")
	}
	if len(agreement.Scope) > 0 || len(agreement.OutOfScope) > 0 {
		b.WriteString("## 功能边界\n")
		for _, s := range agreement.Scope {
			fmt.Fprintf(b, "- 做：%s\n", s)
		}
		for _, s := range agreement.OutOfScope {
			fmt.Fprintf(b, "- 不做：%s\n", s)
		}
		b.WriteString("\n")
	}
}

func writeFullTaskContext(b *strings.Builder, task domain.Task, node domain.WorkflowNodeSpec, in ExecuteNodeInput) {
	fmt.Fprintf(b, "# 任务：%s（当前工作约定口径 v%d）\n\n", task.Title, task.AgreementVersion)
	specMD := strings.TrimSpace(task.Agreement.SpecMarkdown)
	if specMD != "" {
		fmt.Fprintf(b, "## 需求规格说明（Markdown 正文）\n%s\n\n", specMD)
	}
	if task.BusinessSymptom != "" && task.BusinessSymptom != specMD && (specMD == "" || task.BusinessSymptom != task.Agreement.Summary) {
		fmt.Fprintf(b, "## 业务现象 / 需求描述\n%s\n\n", task.BusinessSymptom)
	}
	if specMD == "" && task.Agreement.Summary != "" && task.Agreement.Summary != task.BusinessSymptom {
		fmt.Fprintf(b, "## 当前产品核心目标\n%s\n\n", task.Agreement.Summary)
	}
	if specMD == "" {
		writeStructuredRequirements(b, task.Agreement)
	}
	if len(task.Agreement.ACs) > 0 {
		b.WriteString("## 当前业务验收场景 / AC 列表\n")
		for _, ac := range task.Agreement.ACs {
			writeAcceptanceCriterion(b, ac)
		}
		b.WriteString("\n")
	}
	writeTaskDecisions(b, task.Agreement.Decisions)
	b.WriteString(knowledgeToolGuidance)
	if in.ConversationContext != "" && (node.Kind == "clarify" || node.Kind == "plan") {
		b.WriteString(in.ConversationContext)
		b.WriteString("\n")
	}
	if in.PlanSummary != "" && (node.Kind == "implement" || node.Kind == "review") {
		fmt.Fprintf(b, "## 已批准的施工方案\n%s\n\n", in.PlanSummary)
	}
	if in.PlanNodeSpec != nil && (node.Kind == "implement" || node.Kind == "review") {
		b.WriteString("## 当前工作包分工与前置依赖摘要\n")
		writeWorkPackageDetails(b, in, false)
	}
}

func buildNodePromptWithBreakdown(task domain.Task, node domain.WorkflowNodeSpec, _ string, in ExecuteNodeInput) (string, runtime.PromptBreakdown) {
	var b strings.Builder
	if shouldUseWorkPackageBrief(task, node, in) {
		writeWorkPackageBrief(&b, task, in)
	} else {
		writeFullTaskContext(&b, task, node, in)
	}
	if node.Kind == "plan" && in.PlanCatalog != nil && len(in.PlanCatalog.SubSOPs) > 0 {
		b.WriteString("## 项目可选开发模板与仓库目录（用于可选编排 `execution_plan`）\n")
		b.WriteString("可用开发模板（`sopKey`）：\n")
		for _, item := range in.PlanCatalog.SubSOPs {
			line := fmt.Sprintf("- `%s`：%s", item.SOPKey, item.Name)
			if item.TargetRepo != "" {
				line += fmt.Sprintf("（绑定仓库：`%s`）", item.TargetRepo)
			}
			if item.WhenToUse != "" {
				line += fmt.Sprintf(" — %s", item.WhenToUse)
			}
			b.WriteString(line + "\n")
		}
		if len(in.PlanCatalog.Repos) > 0 {
			b.WriteString("项目代码仓库（`repoKey`）：\n")
			for _, rp := range in.PlanCatalog.Repos {
				role := rp.Role
				if rp.Primary {
					if role != "" {
						role += " · 主仓"
					} else {
						role = "主仓"
					}
				}
				if role != "" {
					fmt.Fprintf(&b, "- `%s`（%s）\n", rp.Name, role)
				} else {
					fmt.Fprintf(&b, "- `%s`\n", rp.Name)
				}
			}
		}
		b.WriteString("编排规则：简单单一改动只需在 `execution_plan` 中放 1 个 `default` 节点；涉及多模板、多仓分工或阶段卡点时可拆分为多个节点并通过 `needs` / `when` / `checkpoint` / `forEach` / `loop`（`maxIterations`）表达。若项目已配置 `_final_gate`，平台会自动在最后运行，无需也不能将其写入 `nodes`。\n\n")
	}
	if node.Kind == "implement" {
		writeReworkItems(&b, in)
	}
	taskEnd := b.Len()
	if node.Kind == "review" {
		writeReviewEvidence(&b, in)
	}

	evidenceEnd := b.Len()
	fmt.Fprintf(&b, "## 当前节点：%s（%s）\n", node.Name, node.Key)
	switch node.Kind {
	case "clarify":
		b.WriteString(`
### 本节点执行纪律（产品澄清）
只讨论业务背景、场景、范围与验收效果。禁止读取仓库、索要代码或接口报文，正文严禁涉及代码、表结构、接口字段等实现细节。
assistant_reply 用 3 行以内说明本轮变更与待对齐点。draft_markdown 写完整需求与本期做/不做的边界；修订或清洗导入原文时增量整理，保留已确认的细节、表格、规则与边界样例。
acs 写可勾选的业务验收场景，区分原文 original 与补全 inferred。仅在歧义影响业务边界时用 questions 提 1–3 个决策题并给出 recommended，其余留空。
调用 submit_clarify_result，有待拍板点设 verdict="need_human"，需求清晰设 verdict="pass"。两者均由用户继续讨论或显式冻结。
`)
	case "plan":
		b.WriteString(`
### 本节点执行纪律（技术方案）
只读核对相关源码、依赖、测试运行器及现有命令，严禁修改文件。基于冻结需求，在 plan_markdown 写清改造步骤、涉及文件、技术边界、冲突与折中方案。
验证点分为「自动化门禁项」和「人工 / 现场验收项」。前者须能在隔离 worktree 用现有命令验证；手工页面、缺失现场报文和真机联调归入后者。
assistant_reply 用 3 行以内说明技术判断或本轮修改。多轮修订保留已确认细节；仅有实质技术取舍时用 questions 提 1–2 题并给出 recommended。
调用 submit_plan_result，待用户显式批准后动工。
`)
	case "implement":
		b.WriteString(`
### 本节点执行纪律（编码实现）
按冻结口径和已批准方案仅修改任务相关文件，范围外发现记入 found_but_untouched。尽量运行相关测试或编译检查。
要求或返工意见与测试基建冲突、需要新增未经批准的依赖或触及「不触碰」红线时，停止相关改动，设 verdict="need_human"，在 escalation_reason 写清阻塞点和可选方案。
调用 submit_implement_result，如实提交变更与验证结果。正常完成设 verdict="pass"，仅在确定无法继续时设 "fail"。
`)
	case "review":
		b.WriteString(`
### 本节点执行纪律（独立审查）
只读核对当前隔离 worktree 的 AC、Diff 和自检报告，禁止改文件、跨目录扫描宿主机或外部历史文档。禁止自行编写或运行开放式临时 Fuzz / 内存探针脚本。必要时仅复跑既有定向单测或上轮最小复现。
ac_coverage 逐项覆盖当前 AC。有 Diff 或测试证据才标 verified 并注明依据，其余标 pending_verification 或 failed。
仅 [P0]/[P1] 交付阻塞项允许 verdict="rework"（功能错误、数据损坏、安全红线、构建/单测失败、直接违反冻结 AC）。优先填 blocking_items，或在 blocking_issues 标严重度前缀。
[P2] 风格、测试偏好和边缘建议归入 non_blocking_notes 或 manual_confirm_items；无因果关系的历史问题记 found_but_untouched。规格冲突、基建覆盖不足或需放宽约束时设 verdict="need_human"，在 escalation_reason 写明争议和建议。
调用 submit_review_result。核心改动正确且无 P0/P1 阻塞时设 verdict="pass"，blocking_issues 留空。
`)
		if len(in.PriorReviewIssues) > 0 {
			b.WriteString(`多轮复审收敛纪律：按原失败条件逐项复核，在 prior_issues_check 记录状态与证据，并在 review_summary 汇总。仅允许因两类来源提出阻塞项：未解决或复发项继续阻塞，origin="prior_unresolved"；新阻塞仅限轮间修复直接造成的 P0/P1 回归，origin="inter_round_regression"，须给出改动位置、可达路径与后果证据。禁止翻查新的历史文档或做边界枚举来追加 [P2] 阻塞项；上轮问题全部解决且无新增严重回归时提交 verdict="pass"。
`)
		}
	default:
		if strings.TrimSpace(node.PromptTemplate) != "" {
			fmt.Fprintf(&b, "\n### 自定义节点指令\n%s\n", strings.TrimSpace(node.PromptTemplate))
		}
		if node.GateTool != "" {
			fmt.Fprintf(&b, "完成后必须调用内置 Gate MCP 工具 `%s` 提交结构化结果。\n", node.GateTool)
		}
	}
	isReReview := node.Kind == "review" && len(in.PriorReviewIssues) > 0
	if !isReReview && strings.TrimSpace(node.PromptTemplate) != "" && (node.Kind == "clarify" || node.Kind == "plan" || node.Kind == "implement" || node.Kind == "review" || node.Kind == "distill") {
		fmt.Fprintf(&b, "\n### 本 SOP 附加节点指令\n%s\n", strings.TrimSpace(node.PromptTemplate))
	}
	if in.PromptOverride != "" {
		fmt.Fprintf(&b, "\n## 本轮人工裁决与补充指令（最高优先级）\n%s\n", in.PromptOverride)
	}
	return nodePromptSections(b.String(), taskEnd, evidenceEnd)
}

func nodePromptSections(prompt string, taskEnd, evidenceEnd int) (string, runtime.PromptBreakdown) {
	return prompt, runtime.PromptBreakdown{
		TaskContextChars:     utf8.RuneCountInString(prompt[:taskEnd]),
		ReviewEvidenceChars:  utf8.RuneCountInString(prompt[taskEnd:evidenceEnd]),
		StageDisciplineChars: utf8.RuneCountInString(prompt[evidenceEnd:]),
	}
}

func detectChangedManifestPaths(pathSlices ...[]string) []string {
	var hits []string
	seen := make(map[string]bool)
	for _, slice := range pathSlices {
		for _, raw := range slice {
			p := strings.TrimSpace(raw)
			if p == "" || seen[p] {
				continue
			}
			base := p
			if idx := strings.LastIndexByte(base, '/'); idx >= 0 {
				base = base[idx+1:]
			}
			switch base {
			case "package.json", "pnpm-lock.yaml", "package-lock.json", "yarn.lock", "pom.xml", "go.mod", "build.gradle", "build.gradle.kts":
				seen[p] = true
				hits = append(hits, p)
			}
		}
	}
	return hits
}

func (e *Engine) buildPlanCatalog(ctx context.Context, proj domain.Project, task domain.Task) domain.PlanCatalog {
	cat := domain.PlanCatalog{
		ProjectID:   proj.ID,
		MaxParallel: proj.EffectiveImplementMaxParallel(),
	}
	sops, err := e.store.ListStageSOPsByStage(ctx, proj.ID, domain.StageImplement)
	hasDefault := false
	if err == nil {
		for _, sop := range sops {
			k := sop.EffectiveSOPKey()
			if k == domain.SOPKeyFinalGate {
				cat.HasFinalGate = true
				continue
			}
			if k == domain.SOPKeyDefault {
				hasDefault = true
			}
			cat.SubSOPs = append(cat.SubSOPs, domain.PlanCatalogSOPItem{
				SOPKey:     k,
				Name:       sop.Name,
				WhenToUse:  sop.WhenToUse,
				TargetRepo: sop.TargetRepo,
			})
		}
	}
	if !hasDefault {
		defSOP := e.ResolveStageSOP(ctx, proj.ID, domain.StageImplement, domain.StandardDeliveryTemplate())
		cat.SubSOPs = append([]domain.PlanCatalogSOPItem{{
			SOPKey:     domain.SOPKeyDefault,
			Name:       defSOP.Name,
			WhenToUse:  defSOP.WhenToUse,
			TargetRepo: defSOP.TargetRepo,
		}}, cat.SubSOPs...)
	}
	for _, r := range proj.Repos {
		cat.Repos = append(cat.Repos, domain.PlanCatalogRepoItem{
			Name:    r.Name,
			Role:    r.Role,
			Primary: r.Primary,
		})
	}
	for _, ac := range task.Agreement.ACs {
		if ac.ID != "" {
			cat.ACIDs = append(cat.ACIDs, ac.ID)
		}
	}
	return cat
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
