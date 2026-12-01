package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/checker"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/harness"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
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

func newRunContext(timeout time.Duration) (context.Context, context.CancelCauseFunc) {
	ctx, cancelCause := context.WithCancelCause(context.Background())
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
	store             repo.Store
	executor          runtime.AgentExecutor
	stageExecutor     StageExecutor
	knowledge         *knowledge.Service
	harness           *harness.Service
	aliases           runtime.AliasConfig
	hub               *EventHub
	eventSeq          atomic.Int64
	mu                sync.Mutex
	shuttingDown      bool
	activeRuns        map[string]struct{}
	workspaceLocker   *WorkspaceLocker
	activeStageInputs map[string]RunStageInput
	activeCancels     map[string]context.CancelCauseFunc
	activeRunDone     map[string]chan struct{}
	WorktreeRoot      string // optional override for isolated git worktree root
	OnEntityChanged   func(entityType, id, projectID, action string)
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
		activeRuns:        make(map[string]struct{}),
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
	stopped, _ := e.reconcileStuckRun(context.Background(), runID, "已手动停止当前执行（已清理残留运行态）")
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

	if cancel != nil {
		cancel(errManualStop)
		if doneCh != nil {
			timer := time.NewTimer(5 * time.Second)
			defer timer.Stop()
			select {
			case <-doneCh:
			case <-timer.C:
			case <-ctx.Done():
			}
		}
		_, _ = e.reconcileStuckRun(ctx, runID, "已手动停止当前执行")
		return true, nil
	}
	if isActive && doneCh != nil {
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		select {
		case <-doneCh:
		case <-timer.C:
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
	projects, err := e.store.ListProjects(ctx)
	if err != nil {
		return 0
	}
	reason := "服务重启中断了上次执行，已自动清理残留运行态，可直接重试继续"
	reconciled := 0
	for _, p := range projects {
		latestByTask, err := e.store.ListLatestRunsByProject(ctx, p.ID)
		if err != nil || len(latestByTask) == 0 {
			continue
		}
		runIDs := make([]string, 0, len(latestByTask))
		runByID := make(map[string]domain.Run, len(latestByTask))
		for _, r := range latestByTask {
			runIDs = append(runIDs, r.ID)
			runByID[r.ID] = r
		}
		batch, err := e.store.ListRunProgressInputs(ctx, runIDs)
		if err != nil {
			continue
		}
		for runID, r := range runByID {
			needsReconcile := r.Status == domain.RunStatusRunning
			if !needsReconcile {
				if data, ok := batch[runID]; ok {
					for _, a := range data.Activations {
						if a.Status == domain.NodeStatusRunning {
							needsReconcile = true
							break
						}
					}
					if !needsReconcile {
						for _, att := range data.Attempts {
							if att.Status == domain.NodeStatusRunning {
								needsReconcile = true
								break
							}
						}
					}
					if !needsReconcile {
						for _, pn := range data.PlanNodes {
							if pn.Status == domain.PlanNodeStatusRunning {
								needsReconcile = true
								break
							}
						}
					}
				}
			}
			if !needsReconcile {
				continue
			}
			if fixed, err := e.reconcileStuckRun(ctx, runID, reason); err == nil && fixed {
				reconciled++
			}
		}
	}
	return reconciled
}

func (e *Engine) reconcileStuckRun(ctx context.Context, runID, reason string) (bool, error) {
	if err := e.acquireRunLock(runID, ""); err != nil {
		if errors.Is(err, ErrRunBusy) || errors.Is(err, ErrWorkspaceBusy) {
			return false, nil
		}
		return false, err
	}
	defer e.releaseRunLock(runID)

	wCtx, wCancel := boundedWriteCtx(ctx)
	defer wCancel()

	run, err := e.store.GetRun(wCtx, runID)
	if err != nil {
		return false, err
	}
	acts, _ := e.store.ListNodeActivations(wCtx, run.ID)
	atts, _ := e.store.ListNodeAttempts(wCtx, run.ID)
	planNodes, _ := e.store.ListStagePlanNodesByRun(wCtx, run.ID)

	now := time.Now().UTC()
	changed := false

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
		if uErr := e.store.UpdateNodeAttempt(wCtx, atts[i]); uErr == nil {
			changed = true
		}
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
		if uErr := e.store.UpdateStagePlanNode(wCtx, planNodes[i]); uErr == nil {
			changed = true
		}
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
		if uErr := e.store.UpdateNodeActivation(wCtx, acts[i]); uErr == nil {
			changed = true
		}
	}

	if run.Status == domain.RunStatusRunning {
		run.Status = domain.RunStatusCancelled
		run.UpdatedAt = now
		if uErr := e.store.UpdateRun(wCtx, run); uErr == nil {
			changed = true
		}
	}

	if !changed {
		return false, nil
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
		if err := e.acquireRunLock(r.ID, ""); err != nil {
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

func (e *Engine) registerRunCancel(runID string, cancel context.CancelCauseFunc) {
	e.mu.Lock()
	if e.shuttingDown {
		// This run acquired its lock before shutdown and registered after it began.
		e.mu.Unlock()
		cancel(errServerShutdown)
		return
	}
	if e.activeCancels == nil {
		e.activeCancels = make(map[string]context.CancelCauseFunc)
	}
	e.activeCancels[runID] = cancel
	e.mu.Unlock()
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

// CreateTaskInput supports minimalist business-first task creation:
// only ProjectID + BusinessSymptom (Title auto-derived if empty) are needed; technical parameters inherit from Project.
type CreateTaskInput struct {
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

	workspacePath, resolvedBranch, resolvedBase, wsErr := resolveWorkspaceSelection(ctx, proj, in.WorkspaceMode, in.WorkspacePath)
	if wsErr != nil {
		return CreateTaskResult{}, wsErr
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

	task := domain.Task{
		ID:               uuid.NewString(),
		ProjectID:        proj.ID,
		Title:            title,
		BusinessSymptom:  symptom,
		AgreementVersion: 1,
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
	if err := e.store.CreateTask(ctx, task); err != nil {
		return CreateTaskResult{}, fmt.Errorf("create task: %w", err)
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
	if err := e.store.CreateRun(ctx, run); err != nil {
		return CreateTaskResult{}, fmt.Errorf("create run: %w", err)
	}

	// Pre-create initial StageActivation for the entry L1 stage, freezing its resolved StageSOP.
	if hasEntry {
		actStatus := domain.NodeStatusPending
		triggeredBy := "initial"
		if seedClarify {
			actStatus = domain.NodeStatusWaitingHuman
			triggeredBy = "import"
		}
		var entrySOPPtr *domain.StageSOP
		if domain.SupportsStageSOP(entryStage.Key) {
			resolvedSOP := e.ResolveStageSOP(ctx, proj.ID, entryStage.Key, tpl)
			entrySOPPtr = &resolvedSOP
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
		if err := e.store.CreateNodeActivation(ctx, act); err != nil {
			return CreateTaskResult{}, fmt.Errorf("create initial activation: %w", err)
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
			if err := e.store.CreateNodeAttempt(ctx, attempt); err != nil {
				return CreateTaskResult{}, fmt.Errorf("create imported clarify draft attempt: %w", err)
			}
			_ = e.upsertStageHumanGate(ctx, domain.StageClarify, task, run, attempt, seedPayload)
		}
	}

	return CreateTaskResult{Task: task, Run: run}, nil
}

// SwitchRunWorkflow swaps the DeliveryFlow / WorkflowTemplate of an untouched Run before real execution
// (0 attempts, OR an untouched imported-markdown seed draft) and reconciles the initial activation.
func (e *Engine) SwitchRunWorkflow(ctx context.Context, runID, workflowTemplateID string) (domain.Run, error) {
	if err := e.acquireRunLock(runID, ""); err != nil {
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
	if isZeroAttempt {
		for _, a := range activations {
			_ = e.store.DeleteNodeActivation(ctx, a.ID)
		}
		if hasEntry {
			var sopPtr *domain.StageSOP
			if domain.SupportsStageSOP(entryStage.Key) {
				sop := e.ResolveStageSOP(ctx, run.ProjectID, entryStage.Key, tpl)
				sopPtr = &sop
			}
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
			if err := e.store.CreateNodeActivation(ctx, newAct); err != nil {
				return domain.Run{}, err
			}
		}
	} else {
		// Untouched imported markdown seed draft: remove old unexecuted seed attempt & activations
		// cleanly so switching to a non-clarify flow starts cleanly at Round 1 with Agreement & ACs intact.
		e.cancelPendingGatesForStages(ctx, run.ID, []domain.StageKey{domain.StageClarify}, now)
		seed := attempts[0]
		_ = e.store.DeleteNodeAttempt(ctx, seed.ID)
		for _, a := range activations {
			_ = e.store.DeleteNodeActivation(ctx, a.ID)
		}

		if hasEntry {
			var sopPtr *domain.StageSOP
			if domain.SupportsStageSOP(entryStage.Key) {
				sop := e.ResolveStageSOP(ctx, run.ProjectID, entryStage.Key, tpl)
				sopPtr = &sop
			}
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
				if err := e.store.CreateNodeActivation(ctx, newAct); err != nil {
					return domain.Run{}, err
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
				if err := e.store.CreateNodeAttempt(ctx, newSeed); err != nil {
					return domain.Run{}, err
				}
				_ = e.upsertStageHumanGate(ctx, domain.StageClarify, task, run, newSeed, json.RawMessage(seed.GatePayloadJSON))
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
				if err := e.store.CreateNodeActivation(ctx, newAct); err != nil {
					return domain.Run{}, err
				}
				run.Status = domain.RunStatusPending
				task.Status = domain.TaskStatusDraft
			}
			task.UpdatedAt = now
			_ = e.store.UpdateTask(ctx, task)
		}
	}

	if err := e.store.UpdateRun(ctx, run); err != nil {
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
	if err := e.acquireRunLock(in.RunID, ""); err != nil {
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

	if err := e.acquireRunLock(run.ID, ""); err != nil {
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
		bgCtx, cancel := newRunContext(5 * time.Minute)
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

	// Resolve model BEFORE persisting running state so resolution failures still leave a visible failed attempt.
	resolved, resolveErr := runtime.ResolveModel(runtime.ModelResolutionInput{
		AttemptOverrideSpec:  in.ModelOverride,
		AttemptOverrideAlias: in.ModelAlias,
		NodeAlias:            nodeSpec.ModelAlias,
		RunModelOverrides:    run.ModelOverrides,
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

	distillPrompt := buildDistillPrompt(task, run, nodeSpec, e.loadDistillContextSummary(ctx, task.ID, run.ID), in.PromptOverride)
	execRes, execErr := e.executor.Execute(ctx, runtime.ExecuteRequest{
		Knowledge:     knowledgeInput,
		AttemptID:     attempt.ID,
		ProjectID:     proj.ID,
		WorkspacePath: act.WorkspacePath,
		Model:         resolved.Spec,
		Prompt:        distillPrompt,
		GateTool:      nodeSpec.GateTool,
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
						createdIDs = append(createdIDs, item.ID)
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

func buildDistillPrompt(task domain.Task, run domain.Run, node domain.WorkflowNodeSpec, deliverySummary, override string) string {
	var b strings.Builder
	b.WriteString(knowledgeToolGuidance)
	fmt.Fprintf(&b, "# 交付后知识与经验蒸馏：%s（口径 v%d）\n\n", task.Title, task.AgreementVersion)
	if task.Agreement.Summary != "" {
		fmt.Fprintf(&b, "## 需求目标\n%s\n\n", task.Agreement.Summary)
	}
	if deliverySummary != "" {
		b.WriteString(deliverySummary)
	}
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
	return b.String()
}

// StartNodeAsync acquires the per-Run lock synchronously and launches ExecuteNode in a background goroutine.
func (e *Engine) StartNodeAsync(in ExecuteNodeInput) error {
	if err := e.acquireRunLock(in.RunID, ""); err != nil {
		return err
	}
	ctx, cancel := newRunContext(10 * time.Minute)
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
	if err := e.acquireRunLock(in.RunID, ""); err != nil {
		return err
	}
	ctx, cancel := newRunContext(20 * time.Minute)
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
	if err := e.acquireRunLock(in.RunID, ""); err != nil {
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
		e.markRunReceiptsStale(ctx, run.ID, run.TaskID, reason)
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
				e.markRunReceiptsStale(ctx, run.ID, run.TaskID, "开发实现阶段已重新执行，旧回执已标为 stale")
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
	if strings.TrimSpace(in.SpecMarkdown) != "" {
		task.Agreement.SpecMarkdown = strings.TrimSpace(in.SpecMarkdown)
	}
	if len(in.UserStories) > 0 {
		task.Agreement.UserStories = in.UserStories
	}
	if len(in.Scope) > 0 {
		task.Agreement.Scope = in.Scope
	}
	if len(in.OutOfScope) > 0 {
		task.Agreement.OutOfScope = in.OutOfScope
	}
	if len(in.OpenAssumptions) > 0 {
		task.Agreement.OpenAssumptions = in.OpenAssumptions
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
// enforces stage verification gates (e.g. plan review/check must pass before approval), and wakes the paused Run.
func (e *Engine) ResolveHumanGate(ctx context.Context, in ResolveHumanGateInput) (domain.HumanGate, error) {
	initialGate, err := e.store.GetHumanGate(ctx, in.GateID)
	if err != nil {
		return domain.HumanGate{}, err
	}
	if initialGate.RunID != "" {
		if err := e.acquireRunLock(initialGate.RunID, ""); err != nil {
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

	if gate.NodeKey == "clarify" || gate.NodeKey == "plan" {
		run, err := e.store.GetRun(ctx, gate.RunID)
		if err != nil {
			return domain.HumanGate{}, err
		}
		task, err := e.store.GetTask(ctx, gate.TaskID)
		if err != nil {
			return domain.HumanGate{}, err
		}
		targetStage := domain.StageKey(gate.NodeKey)
		latestAct, hasAct := e.latestStageActivation(ctx, run.ID, targetStage)
		if !hasAct || latestAct.Status == domain.NodeStatusSkipped {
			return domain.HumanGate{}, fmt.Errorf("%w: 当前阶段激活无效，不能提交确认", ErrStageConflict)
		}
		attempts, _ := e.store.ListNodeAttempts(ctx, run.ID)
		var draftAtt *domain.NodeAttempt
		for i := len(attempts) - 1; i >= 0; i-- {
			a := attempts[i]
			if a.ActivationID == latestAct.ID && (a.StepKind == "" || a.StepKind == domain.StepKindAgent) && !a.Stale && a.Status != domain.NodeStatusFailed && a.Status != domain.NodeStatusRunning {
				draftAtt = &attempts[i]
				break
			}
		}
		if draftAtt == nil {
			return domain.HumanGate{}, fmt.Errorf("%w: 当前阶段尚无有效的最新草案", ErrInvalidAdvance)
		}
		if gate.AttemptID != "" && gate.AttemptID != draftAtt.ID {
			return domain.HumanGate{}, fmt.Errorf("%w: 该确认卡对应旧版草案，请刷新后使用最新草案确认", ErrStageConflict)
		}
		if gate.NodeKey == "plan" {
			if draftAtt.AgreementVersion > 0 && draftAtt.AgreementVersion != task.AgreementVersion {
				return domain.HumanGate{}, fmt.Errorf("%w: 该技术方案基于旧口径 v%d（当前口径 v%d），请重新生成方案", ErrStageConflict, draftAtt.AgreementVersion, task.AgreementVersion)
			}
			if proj, pErr := e.store.GetProject(ctx, run.ProjectID); pErr == nil {
				if bindErr := e.ensureRunWorkspaceBound(ctx, &run, proj); bindErr != nil {
					return domain.HumanGate{}, bindErr
				}
			}
		}
		if err := e.validateStageVerificationStepsLocked(ctx, run, latestAct, attempts, *draftAtt, domain.StageDisplayName(targetStage)); err != nil {
			return domain.HumanGate{}, err
		}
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
	// Only clarify gates mutate and freeze the product WorkAgreement; plan gates never bump product AgreementVersion.
	if gate.NodeKey == "clarify" && (gate.ResolvesAgreement || len(in.AddACs) > 0 || len(decisions) > 0 || len(in.ConfirmedACIDs) > 0) {
		updIn := UpdateAgreementInput{
			TaskID:             gate.TaskID,
			AddACs:             in.AddACs,
			AddDecisions:       decisions,
			ConfirmedACIDs:     in.ConfirmedACIDs,
			ConfirmOriginalACs: len(in.ConfirmedACIDs) == 0,
			SourceNodeKey:      gate.NodeKey,
			SourceAttemptID:    gate.AttemptID,
		}
		// Hydrate the un-frozen draft from the producing clarify attempt when freezing.
		if gate.AttemptID != "" {
			if att, attErr := e.store.GetNodeAttempt(ctx, gate.AttemptID); attErr == nil && att.GatePayloadJSON != "" {
				var parsed struct {
					Restatement         string                       `json:"restatement"`
					UserStories         []string                     `json:"user_stories"`
					InScope             []string                     `json:"in_scope"`
					OutOfScope          []string                     `json:"out_of_scope"`
					ACs                 []domain.AcceptanceCriterion `json:"acs"`
					InferredAssumptions []string                     `json:"inferred_assumptions"`
					UpstreamSamples     []string                     `json:"upstream_samples"`
				}
				if json.Unmarshal([]byte(att.GatePayloadJSON), &parsed) == nil {
					updIn.Summary = strings.TrimSpace(parsed.Restatement)
					updIn.UserStories = parsed.UserStories
					updIn.Scope = parsed.InScope
					updIn.OutOfScope = parsed.OutOfScope
					updIn.OpenAssumptions = parsed.InferredAssumptions
					updIn.UpstreamSamples = parsed.UpstreamSamples
					if len(parsed.ACs) > 0 {
						updIn.ReplaceACs = parsed.ACs
					}
				}
			}
		}
		updatedTask, err := e.UpdateAgreement(ctx, updIn)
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
	ReworkNodeKeys    []string                 `json:"reworkNodeKeys,omitempty"`
	DecidedBy         string                   `json:"decidedBy,omitempty"`
	ConfirmedACIDs    []string                 `json:"confirmedAcIds,omitempty"`
	ConfirmAllACs     bool                     `json:"confirmAllAcs,omitempty"`
	AutoStartRework   bool                     `json:"autoStartRework,omitempty"`
}

// DecideAcceptance enforces evidence freshness (including real-time git working tree snapshot check),
// prevents duplicate verdicts on the same receipt, and completes or routes rework.
func (e *Engine) DecideAcceptance(ctx context.Context, in DecideAcceptanceInput) (domain.AcceptanceDecision, error) {
	initialReceipt, err := e.store.GetDeliveryReceipt(ctx, in.DeliveryReceiptID)
	if err != nil {
		return domain.AcceptanceDecision{}, err
	}
	if err := e.acquireRunLock(initialReceipt.RunID, ""); err != nil {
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
		// Real-time git workspace snapshot check at the exact moment of clicking "Accept":
		// detects manual edits in IDE or untracked files added after review!
		effectiveHead := run.CurrentHeadCommit
		snap, snapErr := runtime.SnapshotWorkspace(ctx, run.WorkspacePath)
		if receipt.HeadCommit != "" && run.WorkspacePath != "" && (snapErr != nil || !snap.IsGitRepo || snap.Token == "") {
			receipt.Stale = true
			receipt.StaleReason = "当前代码快照无法读取或工作区不可用，请检查工作区并重新验证后再验收"
			_ = e.store.UpdateDeliveryReceipt(ctx, receipt)
		}
		if snapErr == nil && snap.IsGitRepo && snap.Token != "" {
			effectiveHead = snap.Token
			if receipt.HeadCommit != "" && snap.Token != receipt.HeadCommit && !receipt.Stale {
				reason := fmt.Sprintf("检测到你在审查后修改了工作区代码（回执快照 %s，当前 %s），请重跑审查补齐证据后再验收",
					runtime.FormatSnapshotShort(receipt.HeadCommit), runtime.FormatSnapshotShort(snap.Token))
				receipt.Stale = true
				receipt.StaleReason = reason
				_ = e.store.UpdateDeliveryReceipt(ctx, receipt)
				run.CurrentHeadCommit = snap.Token
				run.UpdatedAt = now
				_ = e.store.UpdateRun(ctx, run)
			}
		}
		if len(receipt.RepoSnapshots) > 0 || len(run.RepoWorkspaces) > 0 {
			proj, pErr := e.store.GetProject(ctx, run.ProjectID)
			if pErr != nil {
				return domain.AcceptanceDecision{}, pErr
			}
			liveSnaps := e.captureRunRepoSnapshots(ctx, proj, run)
			if stale, reason := receipt.EvaluateRepoSnapshotsStale(liveSnaps); stale && !receipt.Stale {
				receipt.Stale = true
				receipt.StaleReason = reason
				_ = e.store.UpdateDeliveryReceipt(ctx, receipt)
				for k, tok := range liveSnaps {
					if rw, ok := run.RepoWorkspaces[k]; ok {
						rw.HeadCommit = tok
						run.RepoWorkspaces[k] = rw
					}
				}
				run.CurrentHeadCommit = effectiveHead
				run.UpdatedAt = now
				_ = e.store.UpdateRun(ctx, run)
			}
		}

		// Allow explicit human confirmation of pending_verification ACs on a fresh, checker-passed receipt
		// (essential for deterministic check -> accept SOPs without a hardcoded AI review node).
		if !receipt.Stale && receipt.CheckerPassed && receipt.AgreementVersion == task.AgreementVersion && (in.ConfirmAllACs || len(in.ConfirmedACIDs) > 0) {
			confirmedSet := make(map[string]bool, len(in.ConfirmedACIDs))
			for _, id := range in.ConfirmedACIDs {
				confirmedSet[id] = true
			}
			changed := false
			for i := range receipt.ACCoverage {
				item := &receipt.ACCoverage[i]
				if item.Status == domain.ACStatusPendingVerification && (in.ConfirmAllACs || confirmedSet[item.ACID]) {
					item.Status = domain.ACStatusVerified
					item.VerifiedInVersion = task.AgreementVersion
					if item.Evidence == "" {
						item.Evidence = "验收人已逐项核对确认"
					} else if !strings.Contains(item.Evidence, "验收人已确认") {
						item.Evidence = item.Evidence + " · 验收人已确认"
					}
					changed = true
				}
			}
			if changed {
				_ = e.store.UpdateDeliveryReceipt(ctx, receipt)
			}
		}

		if ok, reason := receipt.CanAccept(task, effectiveHead); !ok {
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
		if err := e.store.UpdateTask(ctx, task); err != nil {
			return domain.AcceptanceDecision{}, err
		}

		run.Status = domain.RunStatusCompleted
		run.CompletedAt = &now
		run.UpdatedAt = now
		if err := e.store.UpdateRun(ctx, run); err != nil {
			return domain.AcceptanceDecision{}, err
		}

		e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
			"event":   "acceptance_passed",
			"message": fmt.Sprintf("业务验收已通过（口径 v%d @ %s）", task.AgreementVersion, runtime.FormatSnapshotShort(effectiveHead)),
		})
		e.notifyEntityChanged("task", task.ID, task.ProjectID, "updated")

		if run.EffectiveFlow().DistillAfterAccept {
			releaseLockOnReturn = false
			bgCtx, cancel := newRunContext(5 * time.Minute)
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
		nextRound := 1
		if acts, listErr := e.store.ListNodeActivations(ctx, run.ID); listErr == nil {
			for _, a := range acts {
				if a.EffectiveStageKey() == targetStage && a.Round >= nextRound {
					nextRound = a.Round + 1
				}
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
			CreatedAt:         now,
		}
		if err := e.store.CreateAcceptanceDecision(ctx, decision); err != nil {
			return domain.AcceptanceDecision{}, err
		}

		// Cancel downstream gates, mark downstream stage attempts & receipts stale uniformly.
		reason := "业务验收已退回返工：" + decision.Reason
		e.invalidateDownstreamLocked(ctx, run, targetStage, reason, true)

		task.Status = domain.TaskStatusRejected
		task.UpdatedAt = now
		_ = e.store.UpdateTask(ctx, task)

		run.Status = domain.RunStatusPending
		if in.AutoStartRework {
			run.Status = domain.RunStatusRunning
		}
		run.UpdatedAt = now
		_ = e.store.UpdateRun(ctx, run)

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
			if prev, ok := e.latestStageActivation(ctx, run.ID, domain.StageImplement); ok && prev.ExecutionPlan != nil && len(prev.ExecutionPlan.Nodes) > 0 {
				if len(in.ReworkNodeKeys) > 0 {
					// Targeted work-package rework keeps frozen plan & sub-SOP snapshots and preserves unrelated siblings.
					prevImplAct = &prev
					reworkAct.SOPSnapshot = prev.SOPSnapshot
					reworkAct.ExecutionPlan = prev.ExecutionPlan
					reworkAct.SubSOPSnapshots = prev.SubSOPSnapshots
					reworkAct.HarnessSnapshot = prev.HarnessSnapshot
				} else if len(prev.ExecutionPlan.Nodes) > 1 {
					// Full Round+1 multi-node rework refreshes sub-SOP definitions from latest project configuration.
					prevImplAct = &prev
					reworkAct.ExecutionPlan = prev.ExecutionPlan
					allSOPs, _ := e.store.ListStageSOPsByStage(ctx, run.ProjectID, domain.StageImplement)
					refreshed := make(map[string]domain.StageSOP, len(allSOPs))
					for _, s := range allSOPs {
						refreshed[s.EffectiveSOPKey()] = s
					}
					if len(refreshed) > 0 {
						reworkAct.SubSOPSnapshots = refreshed
					} else {
						reworkAct.SubSOPSnapshots = prev.SubSOPSnapshots
					}
				}
				// Single-node plan full Round+1 rework leaves SOPSnapshot=nil & ExecutionPlan=nil
				// so runStageLocked picks up updated StageSOP definitions seamlessly.
			}
		}
		_ = e.store.CreateNodeActivation(ctx, reworkAct)

		if prevImplAct != nil && prevImplAct.ExecutionPlan != nil {
			prevPNs, _ := e.store.ListStagePlanNodes(ctx, prevImplAct.ID)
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
						cloned.Status = domain.PlanNodeStatusSucceeded
						cloned.OutputJSON = oldPN.OutputJSON
						cloned.HumanSignalJSON = oldPN.HumanSignalJSON
						cloned.PassCount = oldPN.PassCount
						cloned.FinishedAt = &now
					}
					_ = e.store.CreateStagePlanNode(ctx, cloned)
				}
			}
		}

		_ = e.store.AppendBreakpointEvent(ctx, domain.BreakpointEvent{
			ID:        uuid.NewString(),
			TaskID:    task.ID,
			RunID:     run.ID,
			NodeKey:   string(targetStage),
			Kind:      domain.BreakpointAcceptanceReject,
			Summary:   fmt.Sprintf("业务验收退回至 %s（第 %d 轮）", targetStage, nextRound),
			Detail:    decision.Reason,
			CreatedAt: now,
		})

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
			bgCtx, cancel := newRunContext(20 * time.Minute)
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
		if attempts, listErr := e.store.ListNodeAttempts(ctx, run.ID); listErr == nil {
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
	}

	// If published from a deterministic check node (no review JSON), inherit summary/untouched/entry
	// from the latest fresh implement agent step so the acceptance receipt stays informative.
	if parsed.ReviewSummary == "" {
		if attempts, listErr := e.store.ListNodeAttempts(ctx, run.ID); listErr == nil {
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
			if pSnap, pErr := runtime.SnapshotWorkspace(ctx, run.WorkspacePath); pErr == nil && pSnap.IsGitRepo && pSnap.Token != "" {
				headCommit = pSnap.Token
			} else {
				headCommit = run.CurrentHeadCommit
			}
		}
		repoSnaps = e.captureRunRepoSnapshots(ctx, proj, run)
	}
	if verifiedSnapshots == nil && headCommit == "" && len(repoSnaps) > 0 {
		if pk := strings.TrimSpace(proj.PrimaryRepoName()); pk != "" && repoSnaps[pk] != "" {
			headCommit = repoSnaps[pk]
		} else {
			rKeys := make([]string, 0, len(repoSnaps))
			for k := range repoSnaps {
				rKeys = append(rKeys, k)
			}
			sort.Strings(rKeys)
			for _, k := range rKeys {
				if repoSnaps[k] != "" {
					headCommit = repoSnaps[k]
					break
				}
			}
		}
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
	return e.store.CreateDeliveryReceipt(ctx, receipt)
}

func (e *Engine) captureRunRepoSnapshots(ctx context.Context, proj domain.Project, run domain.Run) map[string]string {
	if len(run.RepoWorkspaces) == 0 {
		return nil
	}
	snaps := make(map[string]string, len(run.RepoWorkspaces)+1)
	var primaryTok string
	if run.WorkspacePath != "" {
		if pSnap, err := runtime.SnapshotWorkspace(ctx, run.WorkspacePath); err == nil && pSnap.IsGitRepo && pSnap.Token != "" {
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
		if snap, err := runtime.SnapshotWorkspace(ctx, rw.WorkspacePath); err == nil && snap.IsGitRepo && snap.Token != "" {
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
		return nil
	}
	return snaps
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

func buildImplementResumePrompt(task domain.Task, node domain.WorkflowNodeSpec, in ExecuteNodeInput, attemptNum int) string {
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
	return b.String()
}

func buildNodePrompt(task domain.Task, node domain.WorkflowNodeSpec, _ string, in ExecuteNodeInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# 任务：%s（当前工作约定口径 v%d）\n\n", task.Title, task.AgreementVersion)
	specMD := strings.TrimSpace(task.Agreement.SpecMarkdown)
	if specMD != "" {
		fmt.Fprintf(&b, "## 需求规格说明（Markdown 正文）\n%s\n\n", specMD)
	}
	if task.BusinessSymptom != "" && task.BusinessSymptom != specMD && (specMD == "" || task.BusinessSymptom != task.Agreement.Summary) {
		fmt.Fprintf(&b, "## 业务现象 / 需求描述\n%s\n\n", task.BusinessSymptom)
	}
	if specMD == "" && task.Agreement.Summary != "" && task.Agreement.Summary != task.BusinessSymptom {
		fmt.Fprintf(&b, "## 当前产品核心目标\n%s\n\n", task.Agreement.Summary)
	}
	if specMD == "" && len(task.Agreement.UserStories) > 0 {
		b.WriteString("## 用户故事\n")
		for _, us := range task.Agreement.UserStories {
			fmt.Fprintf(&b, "- %s\n", us)
		}
		b.WriteString("\n")
	}
	if specMD == "" && (len(task.Agreement.Scope) > 0 || len(task.Agreement.OutOfScope) > 0) {
		b.WriteString("## 功能边界\n")
		for _, s := range task.Agreement.Scope {
			fmt.Fprintf(&b, "- 做：%s\n", s)
		}
		for _, s := range task.Agreement.OutOfScope {
			fmt.Fprintf(&b, "- 不做：%s\n", s)
		}
		b.WriteString("\n")
	}
	if len(task.Agreement.ACs) > 0 {
		b.WriteString("## 当前业务验收场景 / AC 列表\n")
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
	b.WriteString(knowledgeToolGuidance)
	if in.ConversationContext != "" && (node.Kind == "clarify" || node.Kind == "plan") {
		b.WriteString(in.ConversationContext)
		b.WriteString("\n")
	}
	if in.PlanSummary != "" && (node.Kind == "implement" || node.Kind == "review") {
		fmt.Fprintf(&b, "## 已批准的施工方案\n%s\n\n", in.PlanSummary)
	}
	if in.PlanNodeSpec != nil && (node.Kind == "implement" || node.Kind == "review") {
		b.WriteString("## 当前工作包分工与前置依赖摘要\n")
		title := in.PlanNodeSpec.Title
		if title == "" {
			title = in.PlanNodeSpec.ID
		}
		fmt.Fprintf(&b, "- 工作包：%s（`%s`）\n", title, in.PlanNodeKey)
		if in.PlanNodeSpec.RepoKey != "" {
			fmt.Fprintf(&b, "- 目标仓库：`%s`\n", in.PlanNodeSpec.RepoKey)
		}
		if len(in.PlanNodeSpec.ACIDs) > 0 {
			fmt.Fprintf(&b, "- 关联 AC：%s\n", strings.Join(in.PlanNodeSpec.ACIDs, ", "))
		}
		if in.PlanNodeSpec.Objective != "" {
			fmt.Fprintf(&b, "- 本节点具体目标：\n%s\n", in.PlanNodeSpec.Objective)
		}
		if in.ItemPayloadJSON != "" {
			fmt.Fprintf(&b, "- 当前批处理子项输入（索引 #%d）：\n```json\n%s\n```\n", in.ItemIndex, in.ItemPayloadJSON)
		}
		if len(in.UpstreamOutputs) > 0 {
			b.WriteString("- 直接前置工作包产出摘要：\n")
			for depKey, outObj := range in.UpstreamOutputs {
				if raw, err := json.Marshal(outObj); err == nil {
					fmt.Fprintf(&b, "  - `%s`: %s\n", depKey, clipText(string(raw), 1500))
				}
			}
		}
		b.WriteString("\n")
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
	if node.Kind == "review" {
		if len(in.PriorReviewIssues) > 0 {
			fmt.Fprintf(&b, "## 上轮审查阻塞项复核清单（来自第 %d 次审查，请逐项核对是否已修复）\n", in.PriorReviewAttemptNum)
			for i, issue := range in.PriorReviewIssues {
				fmt.Fprintf(&b, "%d. %s\n", i+1, issue)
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
			fmt.Fprintf(&b, "## 本轮修复变更文件清单（自第 %d 次审查 %s → 当前 %s，共 %d 个文件）\n",
				in.PriorReviewAttemptNum,
				runtime.FormatSnapshotShort(in.PriorReviewHeadCommit),
				runtime.FormatSnapshotShort(in.HeadCommit),
				len(in.ReviewDeltaPaths),
			)
			for _, f := range in.ReviewDeltaPaths {
				fmt.Fprintf(&b, "- %s\n", f)
			}
			if len(in.ChangedPaths) > 0 {
				fmt.Fprintf(&b, "\n> 本任务相对基线累计触达 %d 个文件；如需核对完整文件或相对任务基线的累计差异，请直接在只读工作区查阅。\n", len(in.ChangedPaths))
			}
			b.WriteString("\n")
			if strings.TrimSpace(in.ReviewDiff) != "" {
				fmt.Fprintf(&b, "## 自第 %d 次审查以来的轮间 Git Diff\n```diff\n%s\n```\n\n", in.PriorReviewAttemptNum, in.ReviewDiff)
			}
		case "same_tree":
			fmt.Fprintf(&b, "## 自第 %d 次审查以来的轮间变更（代码未变化）\n", in.PriorReviewAttemptNum)
			fmt.Fprintf(&b, "当前代码树快照与第 %d 次审查一致（`%s`），本轮无新增代码修改。如基于新测试证据、冻结契约或人工补充说明调整先前裁决，须在 `review_summary` / `prior_issues_check` 中写清改判依据。\n\n",
				in.PriorReviewAttemptNum,
				runtime.FormatSnapshotShort(in.HeadCommit),
			)
			if len(in.ChangedPaths) > 0 {
				b.WriteString("## 实际变更文件清单（相对任务基线累计参考）\n")
				for _, f := range in.ChangedPaths {
					fmt.Fprintf(&b, "- %s\n", f)
				}
				b.WriteString("\n")
			}
		case "fallback_cumulative":
			fmt.Fprintf(&b, "> 注：第 %d 次审查的代码树快照不可用，以下回退展示本次任务相对基线的累计变更与 Git Diff。\n\n", in.PriorReviewAttemptNum)
			if len(in.ChangedPaths) > 0 {
				b.WriteString("## 实际变更文件清单\n")
				for _, f := range in.ChangedPaths {
					fmt.Fprintf(&b, "- %s\n", f)
				}
				b.WriteString("\n")
			}
			if strings.TrimSpace(in.ReviewDiff) != "" {
				fmt.Fprintf(&b, "## 本次任务累计 Git Diff\n```diff\n%s\n```\n\n", in.ReviewDiff)
			}
		default:
			if len(in.ChangedPaths) > 0 {
				b.WriteString("## 实际变更文件清单\n")
				for _, f := range in.ChangedPaths {
					fmt.Fprintf(&b, "- %s\n", f)
				}
				b.WriteString("\n")
			}
			if strings.TrimSpace(in.ReviewDiff) != "" {
				fmt.Fprintf(&b, "## 本次任务真实增量 Git Diff\n```diff\n%s\n```\n\n", in.ReviewDiff)
			}
		}
		if deps := detectChangedManifestPaths(in.ReviewDeltaPaths, in.ChangedPaths); len(deps) > 0 {
			fmt.Fprintf(&b, "> ⚠️ **依赖清单变更提醒**：本次变更触及依赖/构建清单（`%s`）；请核对是否经过已批准方案授权，若属为满足测试而擅自引入的新增依赖，请明确标注或提交 `verdict=\"need_human\"` 交负责人裁决。\n\n", strings.Join(deps, "`, `"))
		}
	}

	fmt.Fprintf(&b, "## 当前节点：%s（%s）\n", node.Name, node.Key)
	switch node.Kind {
	case "clarify":
		b.WriteString(`
### 本节点执行纪律（纯产品视角 · 自由 Markdown 正文 + 极简结构化内核）
1. **严格站在产品/业务视角，严禁涉及任何代码、源码、表结构、接口字段、类名或技术实现细节**：本阶段面向产品经理与业务方，只关注业务背景、使用场景、功能边界与验收效果；禁止读取仓库文件或索要代码/接口报文。
2. **多轮对话自然协作（不要在回复正文重复贴整份草案）**：
   - ` + "`assistant_reply`" + `：用不超过 3 行的自然口语直接回复用户（说明本轮整理或修改了哪几处、还有哪些业务点建议进一步对齐）；
   - 若这是多轮修订，或是在**清洗外部导入的需求原文**，必须在原稿基础上增量整理，**严禁丢失原文中的关键细节、表格、规则说明与边界样例**。
3. **正文松耦合 + 仅两层极简结构化**：
   - ` + "`draft_markdown`" + `：用清晰易读的 Markdown 编写完整需求正文（推荐小节：` + "`### 背景与目标`" + `、` + "`### 核心能力与边界`" + `（明确本期做/不做）、以及按需补充的规则表/流程/异常说明，不必机械凑模板）；
   - ` + "`acs`" + `：可勾选确认的白话业务验收场景列表（建议用「当…时，用户应看到/能够…」表述，区分原文依据 ` + "`original`" + ` 与你合理补全的 ` + "`inferred`" + `）；
   - ` + "`questions`" + `：可选，仅当存在真正影响业务边界的模糊点时提 1-3 个轻量决策题（给出清晰建议选项与 ` + "`recommended`" + ` 供用户点选，需求明确时留空即可，切勿凑数提问）。
4. **调用内置 Gate 工具**：请调用 ` + "`submit_clarify_result`" + ` 提交本轮回复与草案（有待拍板点设 verdict="need_human"，需求清晰设 verdict="pass"，无论哪个 verdict 都会在界面等用户继续聊或显式冻结）。
`)
	case "plan":
		b.WriteString(`
### 本节点执行纪律（研发技术视角 · 只读扫描源码 · 自由 Markdown 方案 + 可选决策）
1. **严格只读核对真实源码与测试基建**：本阶段首次进入代码仓库，严禁修改任何文件；请快速查阅相关模块代码，并核对目标仓库 ` + "`package.json`" + ` / ` + "`pom.xml`" + ` / ` + "`go.mod`" + ` 实际配置的测试运行器与已有依赖，判断冻结后的产品需求在现有架构下的真实落地方案与技术边界。
2. **精简对话回复与自由 Markdown 技术方案**：
   - ` + "`assistant_reply`" + `：不超过 3 行的自然口语回复，说明本轮看源码后的核心判断或按意见调整了哪几处（不要在回复里重复贴整份方案）；
   - ` + "`plan_markdown`" + `：用清晰易读的 Markdown 编写完整技术方案（推荐包含：` + "`### 方案概述`" + `、` + "`### 改造步骤与涉及文件`" + `、` + "`### 源码技术边界与冲突提示`" + `（若发现与产品需求冲突或高成本点，直接在此写清现实约束与折中建议）、` + "`### 风险与验证点`" + `），可自由使用表格、代码块、接口/上游报文样例与状态流转图；
   - **验证点必须拆分为两类**：在 ` + "`### 风险与验证点`" + ` 中明确区分**「自动化门禁项」**（隔离 worktree 内现有测试命令可直接跑通的断言）与**「人工 / 现场验收项」**（如手工浏览器页 ` + "`browser-fixture.tsx`" + `、隔离环境拿不到的生产脱敏报文、真机宿主联调）。严禁把不可在现有自动化命令中运行的手工页面或缺失现场报文写成阻塞自动化审查的硬条件；
   - 若这是多轮修订，必须在上一版方案基础上增量更新，绝不丢失之前已确认的技术细节。
3. **可选待拍板技术取舍（` + "`questions`" + `）**：仅当存在需要研发/负责人二选一或拍板的技术路线取舍时给出 1-2 个轻量问题与 ` + "`recommended`" + ` 建议选项；方案清晰时留空即可。
4. **必须调用内置 Gate 工具**：完成后务必调用 ` + "`submit_plan_result`" + ` 提交结果（支持用户继续多轮对话调整方案，满意后再显式批准动工）。
`)
	case "implement":
		b.WriteString(`
### 本节点执行纪律（手术刀式编码实现）
1. **严格按冻结口径与已批准方案施工**：仅改动任务直接相关的文件，严禁顺手重构无关历史代码；如发现顺带问题但不在范围内，记录在 found_but_untouched 中。
2. **自测闭环**：修改完成后尽量在工作区运行与本次改动直接相关的测试/编译检查确认无低级错误；提交后平台还会自动运行确定性自检与增量红线扫描。
3. **遇阻上报**：若发现已批准要求或返工意见与仓库现有测试基建冲突、必须擅自新增外部依赖，或触及「不触碰」红线，严禁硬凑实现或擅自装包，应设 ` + "`verdict=\"need_human\"`" + ` 并在 ` + "`escalation_reason`" + ` 写清阻塞点与可选方案交负责人仲裁。
4. **必须调用内置 Gate 工具**：完成后务必调用 ` + "`submit_implement_result`" + `，如实填写 summary、changed_files、found_but_untouched（以及如有的话 verifiable_version / experience_entry），正常完成设 verdict="pass"，遇到基建/边界阻塞设 verdict="need_human"（仅在确定无法继续时设 "fail"）。
`)
	case "review":
		b.WriteString(`
### 本节点执行纪律（异构模型独立审查与交付回执）
1. **严格只读、以实证为准、严守工作区边界**：严禁修改任何文件；仅在当前隔离 worktree 内只读核对源码、Diff 与既有测试报告，**禁止跨出当前隔离 worktree 扫描宿主机其他目录或外部历史文档**，**禁止自行编写或运行开放式临时 Fuzz / 内存探针脚本**枚举范围外输入（仅允许在必要时复跑既有定向单测或上轮已给出的最小复现）；对照上方「当前工作约定 AC 列表」「Git Diff」与「确定性机器自检实测报告」进行客观审查，遵循「改善即批准」原则，不吹毛求疵。
2. **严重度分级与字段边界（仅 P0/P1 允许触发返工）**：
   - ` + "`ac_coverage`" + ` 必须覆盖每一条当前 AC：只有在 Diff 或单测结果中有明确证据支撑时才标 status="verified" 并写明具体证据；否则诚实标为 "pending_verification" 或 "failed"；
   - **仅 P0 / P1 交付阻塞项（功能错误、数据损坏、安全红线、构建/单测失败、直接违反冻结 AC）允许触发 ` + "`verdict=\"rework\"`" + `**。推荐填写结构化 ` + "`blocking_items`" + `（明确 ` + "`severity`" + ` (` + "`P0|P1|P2`" + `)、` + "`origin`" + ` (` + "`plan_ac|prior_unresolved|inter_round_regression`" + `)、` + "`file_line`" + `、` + "`summary`" + `），或在 ` + "`blocking_issues`" + ` 标注 ` + "`[P0]`" + `/` + "`[P1]`" + ` 前缀；
   - **所有 ` + "`[P2]`" + ` 测试形式偏好、代码风格、可维护性或范围外契约建议一律写入 ` + "`non_blocking_notes`" + ` 或 ` + "`manual_confirm_items`" + `**（系统 Gate 会自动过滤纯 P2 返工并转人工仲裁，不会派发无效返工）；与本工作包无因果关系的历史既有问题放 ` + "`found_but_untouched`" + `；
   - 若发现真实规格冲突、仓库测试基建无法覆盖或需放宽方案约束，请提交 ` + "`verdict=\"need_human\"`" + ` 并在 ` + "`escalation_reason`" + ` 写清争议与建议，不要反复打回。核心改动正确且无 P0/P1 阻塞项时设 ` + "`verdict=\"pass\"`" + `（blocking_issues 须为空）。
3. **必须调用内置 Gate 工具**：完成后务必调用 ` + "`submit_review_result`" + ` 提交结构化审查结果。
`)
		if len(in.PriorReviewIssues) > 0 {
			b.WriteString("4. **多轮复审收敛纪律**：先逐项复核上轮阻塞项，在 prior_issues_check 填写 issue、status（resolved / unresolved / regressed）及 evidence，并在 review_summary 汇总结论；所有 unresolved / regressed 条目必须继续列入本轮阻断项。本轮**仅允许因两类来源**提出阻塞项：（1）上轮阻塞项未解决或修复后复发（`origin=\"prior_unresolved\"`，按当时约定的失败条件核销，不在复核时扩写输入集合）；（2）本轮轮间修复代码直接引入的严重 P0/P1 回归（`origin=\"inter_round_regression\"`，须同时给出轮间改动位置、可达触发路径与后果证据）。复审阶段禁止翻查新的历史文档或做边界枚举来追加 [P2] 阻塞项；新发现的边缘建议写入 non_blocking_notes，范围外历史契约争议写 `manual_confirm_items` 或设 `verdict=\"need_human\"`。若上轮阻塞项已全部 resolved 且无本轮引入的 P0/P1 回归，应提交 verdict=\"pass\"。\n")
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
	return b.String()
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
